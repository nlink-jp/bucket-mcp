#!/bin/sh
# Remove what gcs-setup.sh made, as .live/gcs.env names it. The IAM Credentials
# API stays enabled.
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
if gcloud storage buckets describe "gs://$name" >/dev/null 2>&1; then
	gcloud storage rm --recursive "gs://$name" --quiet # every version, and the bucket
fi
# Asked by name: setup may have stopped before it noted the address.
reader=$(gcloud iam service-accounts list --project="$BUCKET_MCP_LIVE_GCP_PROJECT" --filter="email:$name" --format='value(email)')
if [ -n "$reader" ]; then
	gcloud iam service-accounts delete "$reader" --project="$BUCKET_MCP_LIVE_GCP_PROJECT" --quiet
fi
rm -f .live/gcs.env
echo "done"
