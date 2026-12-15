#!/bin/sh
# Remove what s3-setup.sh made, as .live/s3.env names it. The files the objects
# were made from stay in .live/fixtures. If SSE-KMS was never used in the
# account before, S3 made the AWS managed key aws/s3, which nobody can delete
# and which costs nothing to keep.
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

# there runs a command that looks something up. Only an answer that it does not
# exist counts as gone; any other failure stops here and keeps .live/s3.env.
there() {
	if err=$("$@" 2>&1 >/dev/null); then return 0; fi
	case $err in
	*'(404)'* | *NoSuchEntity*) return 1 ;;
	esac
	echo "$err" >&2
	exit 1
}

if there s3 s3api head-bucket --bucket "$name"; then
	# A few dozen versions: one request deletes them all.
	objects=$(s3 s3api list-object-versions --bucket "$name" --max-items 900 --output json \
		--query '{Objects: [Versions, DeleteMarkers][] | [?Key].{Key: Key, VersionId: VersionId}, Quiet: `true`}')
	case $objects in
	*VersionId*) s3 s3api delete-objects --bucket "$name" --delete "$objects" ;;
	esac
	s3 s3api delete-bucket --bucket "$name"
fi
if there s3 iam get-role --role-name "$name"; then
	if there s3 iam get-role-policy --role-name "$name" --policy-name read; then
		s3 iam delete-role-policy --role-name "$name" --policy-name read
	fi
	s3 iam delete-role --role-name "$name"
fi
rm -f .live/s3.env
echo "done. Remove the section [profile $BUCKET_MCP_LIVE_S3_PROFILE] from ~/.aws/config by hand."
