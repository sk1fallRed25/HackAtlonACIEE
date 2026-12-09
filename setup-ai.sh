#!/usr/bin/env bash
# Downloads the AI person-detection model into ai/ (run once, no sudo):
# YOLOX-nano, trained on COCO by Megvii, Apache-2.0 licence, 3.6 MB.
# The hub runs it itself (nn.go): nothing else to install.
set -euo pipefail
cd "$(dirname "$0")"

url=https://github.com/Megvii-BaseDetection/YOLOX/releases/download/0.1.1rc0/yolox_nano.onnx
sum=c789161ed43c8269fcd4e67c67eeeb4e80c622da2eb296a20bc6007bd18a0b7d
out=ai/yolox_nano.onnx

if [ -f "$out" ] && echo "$sum  $out" | sha256sum -c --status; then
	echo "already there: $out"
	exit 0
fi
mkdir -p ai
tmp=$(mktemp ai/.download.XXXXXX)
trap 'rm -f "$tmp"' EXIT
curl -fL --retry 3 -o "$tmp" "$url"
if ! echo "$sum  $tmp" | sha256sum -c --status; then
	echo "the download does not match the expected SHA-256: not used" >&2
	exit 1
fi
chmod 644 "$tmp"
mv "$tmp" "$out"
echo "ok: $out"
