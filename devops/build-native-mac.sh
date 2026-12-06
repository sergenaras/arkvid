#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
BIN_DIR="$ROOT_DIR/bin"
TOOLS_DIR="$BIN_DIR/tools"
FORCE=0

if [[ "${1:-}" == "--force" ]]; then
  FORCE=1
fi

ARCH="$(uname -m)"
if [[ "$ARCH" == "arm64" ]]; then
  DENO_ASSET="deno-aarch64-apple-darwin.zip"
  FFMPEG_ARCH="arm64"
else
  DENO_ASSET="deno-x86_64-apple-darwin.zip"
  FFMPEG_ARCH="amd64"
fi

mkdir -p "$TOOLS_DIR"

echo "==> [1/5] arkvid Go ikili dosyası derleniyor..."
(
  cd "$ROOT_DIR/kodlar"
  CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o "$BIN_DIR/arkvid" ./cmd/arkvid
)

if [[ "$FORCE" -eq 1 || ! -x "$TOOLS_DIR/whisper-cli" ]]; then
  echo "==> [2/5] whisper.cpp (Apple Metal GPU + Accelerate) derleniyor..."
  TMP_WHISPER="$(mktemp -d)"
  trap 'rm -rf "$TMP_WHISPER"' EXIT
  git clone --depth 1 https://github.com/ggml-org/whisper.cpp.git "$TMP_WHISPER/whisper.cpp"
  cmake -S "$TMP_WHISPER/whisper.cpp" -B "$TMP_WHISPER/build" \
    -DCMAKE_BUILD_TYPE=Release \
    -DBUILD_SHARED_LIBS=OFF \
    -DGGML_METAL=ON \
    -DGGML_METAL_EMBED_LIBRARY=ON \
    -DGGML_ACCELERATE=ON
  cmake --build "$TMP_WHISPER/build" --config Release --target whisper-cli -j"$(sysctl -n hw.ncpu)"
  cp "$TMP_WHISPER/build/bin/whisper-cli" "$TOOLS_DIR/whisper-cli"
  chmod +x "$TOOLS_DIR/whisper-cli"
  rm -rf "$TMP_WHISPER"
  trap - EXIT
else
  echo "==> [2/5] whisper-cli zaten hazır (atlandı)."
fi

if [[ "$FORCE" -eq 1 || ! -x "$TOOLS_DIR/yt-dlp" ]]; then
  echo "==> [3/5] Güncel hafif yt-dlp (zipapp) indiriliyor..."
  curl -fL --progress-bar "https://github.com/yt-dlp/yt-dlp/releases/latest/download/yt-dlp" \
    -o "$TOOLS_DIR/yt-dlp.tmp"
  chmod +x "$TOOLS_DIR/yt-dlp.tmp"
  mv "$TOOLS_DIR/yt-dlp.tmp" "$TOOLS_DIR/yt-dlp"
else
  echo "==> [3/5] yt-dlp zaten hazır (atlandı)."
fi

if [[ "$FORCE" -eq 1 || ! -x "$TOOLS_DIR/deno" ]]; then
  echo "==> [4/5] Statik Deno ($ARCH) indiriliyor..."
  TMP_DENO="$(mktemp -d)"
  curl -fL --progress-bar "https://github.com/denoland/deno/releases/latest/download/${DENO_ASSET}" \
    -o "$TMP_DENO/deno.zip"
  unzip -qo "$TMP_DENO/deno.zip" -d "$TMP_DENO"
  mv "$TMP_DENO/deno" "$TOOLS_DIR/deno"
  chmod +x "$TOOLS_DIR/deno"
  rm -rf "$TMP_DENO"
else
  echo "==> [4/5] deno zaten hazır (atlandı)."
fi

if [[ "$FORCE" -eq 1 || ! -x "$TOOLS_DIR/ffmpeg" || ! -x "$TOOLS_DIR/ffprobe" ]]; then
  echo "==> [5/5] Statik FFmpeg & FFprobe ($FFMPEG_ARCH) indiriliyor..."
  TMP_FF="$(mktemp -d)"
  for tool in ffmpeg ffprobe; do
    curl -fL --progress-bar "https://ffmpeg.martin-riedl.de/redirect/latest/macos/${FFMPEG_ARCH}/release/${tool}.zip" \
      -o "$TMP_FF/${tool}.zip"
    unzip -qo "$TMP_FF/${tool}.zip" -d "$TMP_FF/$tool"
    FOUND="$(find "$TMP_FF/$tool" -type f -name "$tool" | head -n 1)"
    if [[ -z "$FOUND" ]]; then
      echo "Hata: $tool arşivi içinden çıkarılamadı." >&2
      rm -rf "$TMP_FF"
      exit 1
    fi
    mv "$FOUND" "$TOOLS_DIR/$tool"
    chmod +x "$TOOLS_DIR/$tool"
  done
  rm -rf "$TMP_FF"
else
  echo "==> [5/5] ffmpeg ve ffprobe zaten hazır (atlandı)."
fi

xattr -dr com.apple.quarantine "$BIN_DIR" 2>/dev/null || true

echo ""
echo "✓ Native macOS paketi hazır:"
ls -lh "$BIN_DIR/arkvid" "$TOOLS_DIR/"
