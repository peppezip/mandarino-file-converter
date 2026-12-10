#!/usr/bin/env bash
# Downloads the helper programs bundled with Mandarino releases into third_party/:
#
#   third_party/windows/ffmpeg.exe    FFmpeg (GPL build by BtbN)   https://github.com/BtbN/FFmpeg-Builds
#   third_party/windows/pdfium.dll    PDFium (bblanchon)           https://github.com/bblanchon/pdfium-binaries
#   third_party/linux/ffmpeg          static FFmpeg for Linux x86-64
#   third_party/linux/libpdfium.so    PDFium for Linux x86-64
#
# and, for "No BG" (background removal), on both platforms:
#
#   onnxruntime.dll / libonnxruntime.so   ONNX Runtime (Microsoft, MIT)  https://github.com/microsoft/onnxruntime
#   models/isnet-general-use.onnx         IS-Net model (Apache-2.0)      https://github.com/xuebinqin/DIS
#   msvcp140*.dll, vcruntime140*.dll      Visual C++ runtime needed by onnxruntime.dll (Windows only)
#
# Usage: scripts/fetch-deps.sh [windows|linux|all]   (default: all)
set -euo pipefail

FFMPEG_BASE="https://github.com/BtbN/FFmpeg-Builds/releases/download/latest"
PDFIUM_BASE="https://github.com/bblanchon/pdfium-binaries/releases/latest/download"
ORT_VERSION="1.32.0"
ORT_BASE="https://github.com/microsoft/onnxruntime/releases/download/v$ORT_VERSION"
MODEL_URL="https://github.com/danielgatis/rembg/releases/download/v0.0.0/isnet-general-use.onnx"
MODEL_SHA256="60920e99c45464f2ba57bee2ad08c919a52bbf852739e96947fbb4358c0d964a"
# The Visual C++ runtime DLLs, as packaged on PyPI (unmodified Microsoft files).
MSVC_WHEEL="https://files.pythonhosted.org/packages/c2/6e/7ba5696e9d8c1bcb01352f06e441497c308e84f75aba598400646ab31ca7/msvc_runtime-14.51.36231-cp313-cp313-win_amd64.whl"
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

fetch() { echo "  downloading $1"; curl -fsSL --retry 3 -o "$2" "$1"; }

# model <dir>: the IS-Net model (178 MB), downloaded once and checked.
model() {
  mkdir -p "$1/models"
  local f="$1/models/isnet-general-use.onnx"
  if [ ! -f "$f" ] || ! echo "$MODEL_SHA256  $f" | sha256sum -c --status; then
    fetch "$MODEL_URL" "$f"
    echo "$MODEL_SHA256  $f" | sha256sum -c --quiet
  fi
}

# ort_license <extracted ORT folder> <dest>: license plus third party notices.
ort_license() {
  { cat "$1/LICENSE"; echo; echo "----- Third party notices -----"; cat "$1/ThirdPartyNotices.txt"; } > "$2/ONNXRuntime-LICENSE.txt"
}

windows() {
  local out="$ROOT/third_party/windows"
  mkdir -p "$out"
  echo "Windows dependencies -> $out"
  fetch "$FFMPEG_BASE/ffmpeg-master-latest-win64-gpl.zip" "$TMP/ffmpeg-win.zip"
  unzip -q -o "$TMP/ffmpeg-win.zip" -d "$TMP/ffmpeg-win"
  cp "$(find "$TMP/ffmpeg-win" -name ffmpeg.exe | head -1)" "$out/ffmpeg.exe"
  fetch "$PDFIUM_BASE/pdfium-win-x64.tgz" "$TMP/pdfium-win.tgz"
  mkdir -p "$TMP/pdfium-win" && tar -xzf "$TMP/pdfium-win.tgz" -C "$TMP/pdfium-win"
  cp "$TMP/pdfium-win/bin/pdfium.dll" "$out/pdfium.dll"
  cp "$TMP/pdfium-win/LICENSE" "$out/PDFium-LICENSE.txt" 2>/dev/null || true
  fetch "$ORT_BASE/onnxruntime-win-x64-$ORT_VERSION.zip" "$TMP/ort-win.zip"
  unzip -q -o "$TMP/ort-win.zip" -d "$TMP/ort-win"
  cp "$TMP/ort-win/onnxruntime-win-x64-$ORT_VERSION/lib/onnxruntime.dll" "$out/"
  ort_license "$TMP/ort-win/onnxruntime-win-x64-$ORT_VERSION" "$out"
  fetch "$MSVC_WHEEL" "$TMP/msvc.whl"
  unzip -q -o -j "$TMP/msvc.whl" '*/Scripts/msvcp140.dll' '*/Scripts/msvcp140_1.dll' \
    '*/Scripts/vcruntime140.dll' '*/Scripts/vcruntime140_1.dll' -d "$out"
  unzip -q -o -p "$TMP/msvc.whl" '*/licenses/LICENSE' > "$out/MSVC-Runtime-LICENSE.txt"
  model "$out"
}

linux() {
  local out="$ROOT/third_party/linux"
  mkdir -p "$out"
  echo "Linux dependencies -> $out"
  fetch "$FFMPEG_BASE/ffmpeg-master-latest-linux64-gpl.tar.xz" "$TMP/ffmpeg-linux.tar.xz"
  mkdir -p "$TMP/ffmpeg-linux" && tar -xJf "$TMP/ffmpeg-linux.tar.xz" -C "$TMP/ffmpeg-linux"
  cp "$(find "$TMP/ffmpeg-linux" -type f -name ffmpeg | head -1)" "$out/ffmpeg"
  chmod +x "$out/ffmpeg"
  fetch "$PDFIUM_BASE/pdfium-linux-x64.tgz" "$TMP/pdfium-linux.tgz"
  mkdir -p "$TMP/pdfium-linux" && tar -xzf "$TMP/pdfium-linux.tgz" -C "$TMP/pdfium-linux"
  cp "$TMP/pdfium-linux/lib/libpdfium.so" "$out/libpdfium.so"
  cp "$TMP/pdfium-linux/LICENSE" "$out/PDFium-LICENSE.txt" 2>/dev/null || true
  fetch "$ORT_BASE/onnxruntime-linux-x64-$ORT_VERSION.tgz" "$TMP/ort-linux.tgz"
  mkdir -p "$TMP/ort-linux" && tar -xzf "$TMP/ort-linux.tgz" -C "$TMP/ort-linux"
  cp -L "$TMP/ort-linux/onnxruntime-linux-x64-$ORT_VERSION/lib/libonnxruntime.so.$ORT_VERSION" "$out/libonnxruntime.so"
  ort_license "$TMP/ort-linux/onnxruntime-linux-x64-$ORT_VERSION" "$out"
  model "$out"
}

case "${1:-all}" in
  windows) windows ;;
  linux) linux ;;
  all) windows; linux ;;
  *) echo "usage: $0 [windows|linux|all]" >&2; exit 2 ;;
esac
echo "Done."
