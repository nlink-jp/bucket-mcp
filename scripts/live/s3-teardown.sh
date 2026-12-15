#!/bin/sh
# Remove what s3-setup.sh made, as .live/s3.env names it.
set -eu
cd "$(dirname "$0")/../.."
. ./.live/s3.env
name=$BUCKET_MCP_LIVE_S3_BUCKET
case $name in
bucket-mcp-e2e-??????????) ;;
*)
	echo "not a test bucket: $name" >&2
	exit 1
	;;
esac
s3() { aws --profile "$BUCKET_MCP_LIVE_S3_ADMIN" --region "$BUCKET_MCP_LIVE_S3_REGION" "$@"; }

if s3 s3api head-bucket --bucket "$name" >/dev/null 2>&1; then
	# A few dozen versions: one request deletes them all.
	objects=$(s3 s3api list-object-versions --bucket "$name" --max-items 900 --output json \
		--query '{Objects: [Versions, DeleteMarkers][] | [?Key].{Key: Key, VersionId: VersionId}, Quiet: `true`}')
	case $objects in
	*VersionId*) s3 s3api delete-objects --bucket "$name" --delete "$objects" ;;
	esac
	s3 s3api delete-bucket --bucket "$name"
fi
if s3 iam get-role --role-name "$name" >/dev/null 2>&1; then
	s3 iam delete-role-policy --role-name "$name" --policy-name read || true
	s3 iam delete-role --role-name "$name"
fi
rm -f .live/s3.env
echo "done. Remove the section [profile $BUCKET_MCP_LIVE_S3_PROFILE] from ~/.aws/config by hand."
