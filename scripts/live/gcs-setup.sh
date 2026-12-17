#!/bin/sh
# Make the GCS side of the live test: a private, versioned bucket with the test
# objects, and two service accounts you may act as: one can only read it, the
# other can read objects but not list them.
# Enables the IAM Credentials API in the project. Undo with gcs-teardown.sh.
#
#   scripts/live/gcs-setup.sh <project> [location]
set -eu
cd "$(dirname "$0")/../.."
if [ $# -lt 1 ] || [ -z "$1" ]; then
	echo "usage: $0 <project> [location]" >&2
	exit 2
fi
project=$1
location=${2:-us-central1}
if [ -e .live/gcs.env ]; then
	echo ".live/gcs.env exists: run scripts/live/gcs-teardown.sh first" >&2
	exit 1
fi
gcloud auth print-access-token >/dev/null # stops here when signed out
me=$(gcloud config get-value account 2>/dev/null)
name=bucket-mcp-e2e-$(openssl rand -hex 5)
. scripts/live/fixtures.sh

# Written before anything is made, so that teardown knows what to look for.
cat > .live/gcs.env <<ENV
BUCKET_MCP_LIVE_GCS_BUCKET='$name'
BUCKET_MCP_LIVE_GCP_PROJECT='$project'
ENV

echo "bucket"
gcloud storage buckets create "gs://$name" --project="$project" --location="$location" \
	--uniform-bucket-level-access --public-access-prevention --soft-delete-duration=0 --quiet
gcloud storage buckets update "gs://$name" --versioning --quiet

echo "objects"
# The JSON API, not `gcloud storage cp`, which gives ?, # and * a meaning.
put() { # key, file, more metadata as JSON
	{
		printf -- '--fixture\r\nContent-Type: application/json; charset=UTF-8\r\n\r\n{"name":"%s"%s}\r\n' "$1" "${3:-}"
		printf -- '--fixture\r\nContent-Type: text/plain\r\n\r\n'
		cat ".live/fixtures/$2"
		printf '\r\n--fixture--\r\n'
	} > .live/fixtures/body
	printf 'Authorization: Bearer %s\n' "$(gcloud auth print-access-token)" |
		curl -sSf -o /dev/null -H @- -H 'Content-Type: multipart/related; boundary=fixture' --data-binary @.live/fixtures/body \
			"https://storage.googleapis.com/upload/storage/v1/b/$name/o?uploadType=multipart"
}
put e2e/text.txt text
put e2e/zero zero
put e2e/long.txt long
put e2e/gz.txt gz ',"contentEncoding":"gzip"'
put e2e/archived text ',"storageClass":"ARCHIVE"'
put 'e2e/special/a b+c%25&?#é 日本.txt' text
put 'e2e/special//double.txt' text
put e2e/folder/ zero
put e2e/binary binary
put e2e/versions.txt v1
put e2e/versions.txt v2
gcloud storage rm "gs://$name/e2e/versions.txt" --quiet
put e2e/versions.txt v3
put e2e/deleted.txt v1
gcloud storage rm "gs://$name/e2e/deleted.txt" --quiet
# For download_objects, as s3-setup.sh makes them; GCS takes no line break.
gcloud storage cp --recursive .live/fixtures/many "gs://$name/" --quiet
put many/CLAUDE.md text
put many/a/same.txt v1
put many/b/same.txt v2
put many/archived text ',"storageClass":"ARCHIVE"'
put many/big big
put many/folder/ zero
put 'many/special/a b+c%25&?#é 日本.txt' text
put 'many/special//double.txt' text
put many/zero zero

echo "reader"
gcloud services enable iamcredentials.googleapis.com --project="$project" --quiet
account() { # id; prints the address
	gcloud iam service-accounts create "$1" --project="$project" --display-name="bucket-mcp live test: reads one bucket" --quiet >&2
	for _ in 1 2 3 4 5 6; do
		address=$(gcloud iam service-accounts list --project="$project" --filter="email~^$1@" --format='value(email)')
		if [ -n "$address" ]; then
			echo "$address"
			return
		fi
		sleep 5
	done
	echo "the new service account is not listed yet; tear down and try again" >&2
	return 1
}
reader=$(account "$name")
echo "BUCKET_MCP_LIVE_GCS_ACCOUNT='$reader'" >> .live/gcs.env
getter=$(account "$name-get")
echo "BUCKET_MCP_LIVE_GCS_GET_ACCOUNT='$getter'" >> .live/gcs.env
# A new account is not known everywhere at once.
bind() {
	for _ in 1 2 3 4 5 6; do
		if "$@" >/dev/null 2>&1; then return; fi
		sleep 5
	done
	"$@" >/dev/null
}
bind gcloud storage buckets add-iam-policy-binding "gs://$name" --member="serviceAccount:$reader" --role=roles/storage.objectViewer --quiet
bind gcloud storage buckets add-iam-policy-binding "gs://$name" --member="serviceAccount:$getter" --role=roles/storage.legacyObjectReader --quiet
for a in "$reader" "$getter"; do
	bind gcloud iam service-accounts add-iam-policy-binding "$a" --project="$project" --member="user:$me" --role=roles/iam.serviceAccountTokenCreator --quiet
done

echo "done. The grants take a minute or two to work; then: make live"
