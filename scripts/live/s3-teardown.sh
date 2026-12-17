#!/bin/sh
# Remove what s3-setup.sh made, as .live/s3.env names it. The KMS key can only
# be scheduled for deletion: it goes after 7 days, and costs nothing until then.
# The files the objects were made from stay in .live/fixtures. If SSE-KMS was
# never used in the account before, S3 made the AWS managed key aws/s3, which
# nobody can delete and which costs nothing to keep.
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
	*'(404)'* | *NoSuchEntity* | *'(NotFoundException)'*) return 1 ;;
	esac
	echo "$err" >&2
	exit 1
}

for b in "$name" "$name-other"; do
	if ! there s3 s3api head-bucket --bucket "$b"; then continue; fi
	# The key with a control character cannot be in the XML of that request.
	odd="many/control$(printf '\001\nx')"
	for v in $(s3 s3api list-object-versions --bucket "$b" --prefix many/control --output text \
		--query '[Versions, DeleteMarkers][] | [?Key].VersionId'); do
		s3 s3api delete-object --bucket "$b" --key "$odd" --version-id "$v" >/dev/null
	done
	# One request deletes up to 1,000 versions.
	while :; do
		objects=$(s3 s3api list-object-versions --bucket "$b" --max-items 900 --output json \
			--query '{Objects: [Versions, DeleteMarkers][] | [?Key].{Key: Key, VersionId: VersionId}, Quiet: `true`}')
		case $objects in
		*VersionId*) ;;
		*) break ;;
		esac
		s3 s3api delete-objects --bucket "$b" --delete "$objects"
	done
	s3 s3api delete-bucket --bucket "$b"
done
for r in "$name" "$name-kms"; do
	if ! there s3 iam get-role --role-name "$r"; then continue; fi
	for policy in read kms; do
		if there s3 iam get-role-policy --role-name "$r" --policy-name "$policy"; then
			s3 iam delete-role-policy --role-name "$r" --policy-name "$policy"
		fi
	done
	s3 iam delete-role --role-name "$r"
done
key=${BUCKET_MCP_LIVE_S3_KMS_KEY:-}
if [ -n "$key" ] && there s3 kms describe-key --key-id "$key"; then
	# Only the key setup made: it carries the bucket's name.
	state=$(s3 kms describe-key --key-id "$key" --query 'KeyMetadata.[Description,KeyState]' --output text)
	case $state in
	"$name"*PendingDeletion) ;;
	"$name"*) s3 kms schedule-key-deletion --key-id "$key" --pending-window-in-days 7 >/dev/null ;;
	*)
		echo "not the test's key: $key" >&2
		exit 1
		;;
	esac
fi
rm -f .live/s3.env
echo "done. Remove the sections [profile $BUCKET_MCP_LIVE_S3_PROFILE] and [profile $BUCKET_MCP_LIVE_S3_PROFILE-kms] from ~/.aws/config by hand."
