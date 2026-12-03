#!/bin/sh
# Recreate the patched protobuf-go tree used by this experiment.
# Pristine source: google.golang.org/protobuf v1.36.12 from the module cache
# (downloaded first if missing). Result: ./protobuf (gitignored).
set -eu
cd "$(dirname "$0")"
VERSION=v1.36.12
SRC="$(go env GOMODCACHE)/google.golang.org/protobuf@$VERSION"
if [ ! -d "$SRC" ]; then
  tmp="$(mktemp -d)"
  (cd "$tmp" && go mod init tmp >/dev/null 2>&1 && go get "google.golang.org/protobuf@$VERSION")
  rm -rf "$tmp"
fi
rm -rf protobuf
cp -a "$SRC" protobuf
chmod -R u+w protobuf
# NOTE: patch(1), not git apply: this directory is inside the protobuf
# repo, where git apply silently no-ops on paths outside the cwd prefix.
(cd protobuf && patch -p1 --no-backup-if-mismatch -s < ../arena.patch)
cp arena_experiment_test.go protobuf/proto/arena_experiment_test.go
grep -q UnmarshalArena protobuf/proto/arena_experiment.go || { echo "patch did not apply"; exit 1; }
echo "patched tree ready in experiments/go-arena/protobuf"
echo "build: (cd protobuf && GOEXPERIMENT=arenas go test ./proto/ -bench BenchmarkArena -benchmem)"
