#!/bin/sh
# Remove what gcs-setup.sh made, as .live/gcs.env names it. The IAM Credentials
# API stays enabled, and the files the objects were made from stay in
# .live/fixtures.
set -eu
cd "$(dirname "$0")/../.."
. ./.live/gcs.env
name=$BUCKET_MCP_LIVE_GCS_BUCKET
case $name in
bucket-mcp-e2e-??????????) ;;
*)
	echo "not a test bucket: $name" >&2
	exit 1
	;;
esac
gcloud auth print-access-token >/dev/null # stops here when signed out
if err=$(gcloud storage buckets describe "gs://$name" 2>&1 >/dev/null); then
	gcloud storage rm --recursive "gs://$name" --quiet # every version, and the bucket
else
	# Only an answer that it does not exist counts as gone.
	case $err in
	*'not found: 404'*) ;;
	*)
		echo "$err" >&2
		exit 1
		;;
	esac
fi
# Asked by name: setup may have stopped before it noted the address.
for id in "$name" "$name-get"; do
	address=$(gcloud iam service-accounts list --project="$BUCKET_MCP_LIVE_GCP_PROJECT" --filter="email~^$id@" --format='value(email)')
	if [ -n "$address" ]; then
		gcloud iam service-accounts delete "$address" --project="$BUCKET_MCP_LIVE_GCP_PROJECT" --quiet
	fi
done
rm -f .live/gcs.env
echo "done"
