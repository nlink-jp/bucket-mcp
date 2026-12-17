#!/bin/sh
# Make the S3 side of the live test: a private, versioned bucket with the test
# objects, an IAM role that can only read it, and a profile that assumes the
# role. For the KMS cases, also a customer managed key ($1 a month, by the hour,
# until its deletion is scheduled), a second bucket that uses the same key, and
# a second role that may decrypt for the first bucket only. Undo with
# s3-teardown.sh.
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
decrypter=$reader-kms
if [ -e .live/s3.env ]; then
	echo ".live/s3.env exists: run scripts/live/s3-teardown.sh first" >&2
	exit 1
fi
for p in "$reader" "$decrypter"; do
	if aws configure list-profiles | grep -qx "$p"; then
		echo "the profile $p is already in ~/.aws/config: remove it first" >&2
		exit 1
	fi
done
s3() { aws --profile "$admin" --region "$region" "$@"; }
account=$(s3 sts get-caller-identity --query Account --output text)
name=bucket-mcp-e2e-$(openssl rand -hex 5)
other=$name-other # teardown derives these two names as well
kmsrole=$name-kms
. scripts/live/fixtures.sh

# Written before anything is made, so that teardown knows what to look for.
cat > .live/s3.env <<ENV
BUCKET_MCP_LIVE_S3_BUCKET='$name'
BUCKET_MCP_LIVE_S3_PROFILE='$reader'
BUCKET_MCP_LIVE_S3_ADMIN='$admin'
BUCKET_MCP_LIVE_S3_REGION='$region'
BUCKET_MCP_LIVE_S3_OTHER_BUCKET='$other'
BUCKET_MCP_LIVE_S3_KMS_PROFILE='$decrypter'
ENV

echo "key"
kmskey=$(s3 kms create-key --description "$name" --query KeyMetadata.Arn --output text)
echo "BUCKET_MCP_LIVE_S3_KMS_KEY='$kmskey'" >> .live/s3.env

echo "buckets"
for b in "$name" "$other"; do
	if [ "$region" = us-east-1 ]; then
		s3 s3api create-bucket --bucket "$b" >/dev/null
	else
		s3 s3api create-bucket --bucket "$b" --create-bucket-configuration "LocationConstraint=$region" >/dev/null
	fi
	s3 s3api put-public-access-block --bucket "$b" --public-access-block-configuration \
		BlockPublicAcls=true,IgnorePublicAcls=true,BlockPublicPolicy=true,RestrictPublicBuckets=true
done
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
# For download_objects, outside e2e/, whose lists the test knows by heart: the
# logs, and keys that are hard on file names or end a call in an odd place.
s3 s3 cp --quiet --recursive .live/fixtures/many "s3://$name/many/"
put many/CLAUDE.md text
put many/a/same.txt v1
put many/b/same.txt v2
put many/archived text --storage-class GLACIER
put many/big big
put "many/control$(printf '\001\nx')" v3
put many/folder/ zero
put 'many/special/a b+c%25&?#é 日本.txt' text
put 'many/special//double.txt' text
put many/zero zero

# Outside e2e/ too. With a bucket key the
# encryption context is the bucket's ARN, without one the object's.
for b in "$name" "$other"; do
	s3 s3api put-object --bucket "$b" --key kms/object-key.txt --body .live/fixtures/text \
		--server-side-encryption aws:kms --ssekms-key-id "$kmskey" --no-bucket-key-enabled >/dev/null
	s3 s3api put-object --bucket "$b" --key kms/bucket-key.txt --body .live/fixtures/text \
		--server-side-encryption aws:kms --ssekms-key-id "$kmskey" --bucket-key-enabled >/dev/null
done

echo "readers"
# Anyone of this account who may assume roles can assume them; all they can do
# is read the test buckets and list bucket names.
for r in "$name" "$kmsrole"; do
	s3 iam create-role --role-name "$r" --description "bucket-mcp live test: reads the test buckets" \
		--assume-role-policy-document '{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Principal":{"AWS":"arn:aws:iam::'"$account"':root"},"Action":"sts:AssumeRole"}]}' >/dev/null
	s3 iam put-role-policy --role-name "$r" --policy-name read --policy-document '{"Version":"2012-10-17","Statement":[
	{"Effect":"Allow","Action":"s3:ListAllMyBuckets","Resource":"*"},
	{"Effect":"Allow","Action":["s3:ListBucket","s3:ListBucketVersions"],"Resource":["arn:aws:s3:::'"$name"'","arn:aws:s3:::'"$other"'"]},
	{"Effect":"Allow","Action":["s3:GetObject","s3:GetObjectVersion"],"Resource":["arn:aws:s3:::'"$name"'/*","arn:aws:s3:::'"$other"'/*"]}]}'
done
# The policy the README shows: this key, through S3, for one bucket.
s3 iam put-role-policy --role-name "$kmsrole" --policy-name kms --policy-document '{"Version":"2012-10-17","Statement":[
	{"Effect":"Allow","Action":"kms:Decrypt","Resource":"'"$kmskey"'","Condition":{
		"StringEquals":{"kms:ViaService":"s3.'"$region"'.amazonaws.com"},
		"StringLike":{"kms:EncryptionContext:aws:s3:arn":["arn:aws:s3:::'"$name"'","arn:aws:s3:::'"$name"'/*"]}}}]}'
profile() { # name, role
	aws configure set "profile.$1.role_arn" "arn:aws:iam::$account:role/$2"
	aws configure set "profile.$1.source_profile" "$admin"
	aws configure set "profile.$1.region" "$region"
}
profile "$reader" "$name"
profile "$decrypter" "$kmsrole"

echo "done. The roles take some seconds to work; then: make live"
