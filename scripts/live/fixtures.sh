# Sourced by the setup scripts, from the repository's root: the files that
# become the test objects. The content is fixed, so both providers hold the
# same. They stay in .live/fixtures, which git ignores.
mkdir -p .live/fixtures
printf 'hello, 世界 🌏\n' > .live/fixtures/text
: > .live/fixtures/zero
# More than one page of read_object.
awk 'BEGIN { for (i = 1; i <= 10000; i++) printf "line %d, 日本\n", i }' > .live/fixtures/long
gzip -nc .live/fixtures/text > .live/fixtures/gz
# 9 MiB that is not text: above the size at which `aws s3 cp` sends an object
# in parts.
openssl enc -aes-128-ctr -K 00000000000000000000000000000000 -iv 00000000000000000000000000000000 \
	-in /dev/zero 2>/dev/null | head -c 9437184 > .live/fixtures/binary || true
[ "$(wc -c < .live/fixtures/binary)" -eq 9437184 ] || { echo "the binary fixture was not made" >&2; exit 1; }
printf 'one\n' > .live/fixtures/v1
printf 'two\n' > .live/fixtures/v2
printf 'three\n' > .live/fixtures/v3
# 1,200 small objects named like logs, for download_objects: ten days, five an
# hour, each with content of its own.
mkdir -p .live/fixtures/many
awk 'BEGIN { for (d = 1; d <= 10; d++) for (h = 0; h < 24; h++) for (n = 0; n < 5; n++) {
	f = sprintf("E1TEST.2026-12-%02d-%02d.%d.txt", d, h, n)
	print "content of " f > (".live/fixtures/many/" f)
	close(".live/fixtures/many/" f)
} }'
# One byte more than download_objects takes.
awk 'BEGIN { printf "x" }' | dd of=.live/fixtures/big bs=1 seek=67108864 2>/dev/null
