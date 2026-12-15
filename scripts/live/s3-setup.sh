#!/bin/sh
# Make the S3 side of the live test: a private, versioned bucket with the test
# objects, an IAM role that can only read it, and a profile that assumes the
# role. Undo with s3-teardown.sh.
#
#   scripts/live/s3-setup.sh <profile to make it with> [region]
set -eu
cd "$(dirname "$0")/../.."
if [ $# -lt 1 ] || [ -z "$1" ]; then
	echo "usage: $0 <profile> [region]" >&2
	exit 2
fi
admin=$1
region=${2:-us-east-1}
reader=bucket-mcp-e2e
if [ -e .live/s3.env ]; then
	echo ".live/s3.env exists: run scripts/live/s3-teardown.sh first" >&2
	exit 1
fi
if aws configure list-profiles | grep -qx "$reader"; then
	echo "the profile $reader is already in ~/.aws/config: remove it first" >&2
	exit 1
fi
s3() { aws --profile "$admin" --region "$region" "$@"; }
account=$(s3 sts get-caller-identity --query Account --output text)
name=bucket-mcp-e2e-$(openssl rand -hex 5)
. scripts/live/fixtures.sh

# Written before anything is made, so that teardown knows what to look for.
cat > .live/s3.env <<ENV
BUCKET_MCP_LIVE_S3_BUCKET='$name'
BUCKET_MCP_LIVE_S3_PROFILE='$reader'
BUCKET_MCP_LIVE_S3_ADMIN='$admin'
BUCKET_MCP_LIVE_S3_REGION='$region'
ENV

echo "bucket"
if [ "$region" = us-east-1 ]; then
	s3 s3api create-bucket --bucket "$name" >/dev/null
else
	s3 s3api create-bucket --bucket "$name" --create-bucket-configuration "LocationConstraint=$region" >/dev/null
fi
s3 s3api put-public-access-block --bucket "$name" --public-access-block-configuration \
	BlockPublicAcls=true,IgnorePublicAcls=true,BlockPublicPolicy=true,RestrictPublicBuckets=true
s3 s3api put-bucket-versioning --bucket "$name" --versioning-configuration Status=Enabled

echo "objects"
put() {
	key=$1 file=$2
	shift 2
	s3 s3api put-object --bucket "$name" --key "$key" --body ".live/fixtures/$file" "$@" >/dev/null
}
put e2e/text.txt text --content-type text/plain
put e2e/zero zero
put e2e/long.txt long --content-type text/plain
put e2e/gz.txt gz --content-type text/plain --content-encoding gzip
put e2e/kms.txt text --server-side-encryption aws:kms
put e2e/archived text --storage-class GLACIER
put 'e2e/special/a b+c%25&?#é 日本.txt' text
put 'e2e/special//double.txt' text
put e2e/folder/ zero
s3 s3 cp --quiet .live/fixtures/binary "s3://$name/e2e/binary"
put e2e/versions.txt v1
put e2e/versions.txt v2
s3 s3api delete-object --bucket "$name" --key e2e/versions.txt >/dev/null
put e2e/versions.txt v3
put e2e/deleted.txt v1
s3 s3api delete-object --bucket "$name" --key e2e/deleted.txt >/dev/null

echo "reader"
# Anyone of this account who may assume roles can assume it; all it can do is
# read the test bucket and list bucket names.
s3 iam create-role --role-name "$name" --description "bucket-mcp live test: reads one bucket" \
	--assume-role-policy-document '{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Principal":{"AWS":"arn:aws:iam::'"$account"':root"},"Action":"sts:AssumeRole"}]}' >/dev/null
s3 iam put-role-policy --role-name "$name" --policy-name read --policy-document '{"Version":"2012-10-17","Statement":[
	{"Effect":"Allow","Action":"s3:ListAllMyBuckets","Resource":"*"},
	{"Effect":"Allow","Action":["s3:ListBucket","s3:ListBucketVersions"],"Resource":"arn:aws:s3:::'"$name"'"},
	{"Effect":"Allow","Action":["s3:GetObject","s3:GetObjectVersion"],"Resource":"arn:aws:s3:::'"$name"'/*"}]}'
aws configure set "profile.$reader.role_arn" "arn:aws:iam::$account:role/$name"
aws configure set "profile.$reader.source_profile" "$admin"
aws configure set "profile.$reader.region" "$region"

echo "done. The role takes some seconds to work; then: make live"
