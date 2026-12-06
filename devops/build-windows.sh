#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
OUT_DIR="$ROOT_DIR/dist/arkvid-windows-amd64"
TOOLS_DIR="$OUT_DIR/tools"
ZIP_PATH="$ROOT_DIR/dist/arkvid-windows-amd64.zip"
FORCE=0

if [[ "${1:-}" == "--force" ]]; then
  FORCE=1
fi

mkdir -p "$TOOLS_DIR"

echo "==> [1/6] arkvid.exe (Windows amd64, sıfır-CGO, windowsgui + System Tray) derleniyor..."
(
  cd "$ROOT_DIR/kodlar"
  CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags="-s -w -H=windowsgui" -o "$OUT_DIR/arkvid.exe" ./cmd/arkvid
)

if [[ "$FORCE" -eq 1 || ! -f "$TOOLS_DIR/yt-dlp.exe" ]]; then
  echo "==> [2/6] yt-dlp.exe indiriliyor..."
  curl -fL --progress-bar "https://github.com/yt-dlp/yt-dlp/releases/latest/download/yt-dlp.exe" \
    -o "$TOOLS_DIR/yt-dlp.exe.tmp"
  mv "$TOOLS_DIR/yt-dlp.exe.tmp" "$TOOLS_DIR/yt-dlp.exe"
else
  echo "==> [2/6] yt-dlp.exe zaten hazır (atlandı)."
fi

if [[ "$FORCE" -eq 1 || ! -f "$TOOLS_DIR/deno.exe" ]]; then
  echo "==> [3/6] deno.exe (Windows x64) indiriliyor..."
  TMP_DENO="$(mktemp -d)"
  curl -fL --progress-bar "https://github.com/denoland/deno/releases/latest/download/deno-x86_64-pc-windows-msvc.zip" \
    -o "$TMP_DENO/deno.zip"
  unzip -qo "$TMP_DENO/deno.zip" -d "$TMP_DENO"
  mv "$TMP_DENO/deno.exe" "$TOOLS_DIR/deno.exe"
  rm -rf "$TMP_DENO"
else
  echo "==> [3/6] deno.exe zaten hazır (atlandı)."
fi

if [[ "$FORCE" -eq 1 || ! -f "$TOOLS_DIR/ffmpeg.exe" || ! -f "$TOOLS_DIR/ffprobe.exe" ]]; then
  echo "==> [4/6] ffmpeg.exe ve ffprobe.exe (Windows x64 statik) indiriliyor..."
  TMP_FF="$(mktemp -d)"
  curl -fL --progress-bar "https://github.com/BtbN/FFmpeg-Builds/releases/download/latest/ffmpeg-master-latest-win64-gpl.zip" \
    -o "$TMP_FF/ffmpeg.zip"
  unzip -qo "$TMP_FF/ffmpeg.zip" "*/bin/ffmpeg.exe" "*/bin/ffprobe.exe" -d "$TMP_FF/out"
  FF_BIN="$(find "$TMP_FF/out" -type f -name "ffmpeg.exe" | head -n 1)"
  FP_BIN="$(find "$TMP_FF/out" -type f -name "ffprobe.exe" | head -n 1)"
  if [[ -z "$FF_BIN" || -z "$FP_BIN" ]]; then
    echo "Hata: ffmpeg.exe veya ffprobe.exe bulunamadı." >&2
    rm -rf "$TMP_FF"
    exit 1
  fi
  mv "$FF_BIN" "$TOOLS_DIR/ffmpeg.exe"
  mv "$FP_BIN" "$TOOLS_DIR/ffprobe.exe"
  rm -rf "$TMP_FF"
else
  echo "==> [4/6] ffmpeg.exe ve ffprobe.exe zaten hazır (atlandı)."
fi

if [[ "$FORCE" -eq 1 || ! -f "$TOOLS_DIR/whisper-cli.exe" ]]; then
  echo "==> [5/6] whisper-cli.exe (Windows x64) indiriliyor..."
  WHISPER_URL="$(curl -fsSL "https://api.github.com/repos/ggml-org/whisper.cpp/releases?per_page=10" | python3 -c '
import sys, json
for rel in json.load(sys.stdin):
    for a in rel.get("assets", []):
        if a.get("name") == "whisper-bin-x64.zip":
            print(a["browser_download_url"])
            sys.exit(0)
')"
  if [[ -z "$WHISPER_URL" ]]; then
    echo "Hata: whisper-bin-x64.zip indirme adresi bulunamadı." >&2
    exit 1
  fi
  TMP_W="$(mktemp -d)"
  curl -fL --progress-bar "$WHISPER_URL" -o "$TMP_W/whisper.zip"
  unzip -qo "$TMP_W/whisper.zip" -d "$TMP_W/out"
  W_CLI="$(find "$TMP_W/out" -type f -name "whisper-cli.exe" | head -n 1)"
  if [[ -z "$W_CLI" ]]; then
    echo "Hata: whisper-cli.exe bulunamadı." >&2
    rm -rf "$TMP_W"
    exit 1
  fi
  mv "$W_CLI" "$TOOLS_DIR/whisper-cli.exe"
  # Copy required whisper/ggml DLLs alongside whisper-cli.exe
  find "$TMP_W/out" -type f -name "*.dll" -exec cp {} "$TOOLS_DIR/" \;
  rm -rf "$TMP_W"
else
  echo "==> [5/6] whisper-cli.exe zaten hazır (atlandı)."
fi

echo "==> [6/6] Windows başlatıcıları (.bat) ve ZIP paketi oluşturuluyor..."

cat >"$OUT_DIR/arkvid-baslat.bat" <<'EOF'
@echo off
start "" "%~dp0arkvid.exe"
EOF

cat >"$OUT_DIR/arkvid-doctor.bat" <<'EOF'
@echo off
chcp 65001 >nul
"%~dp0arkvid.exe" doctor
echo.
pause
EOF

cat >"$OUT_DIR/NASIL-KULLANILIR.txt" <<'EOF'
arkvid — Taşınabilir Windows x64 Paketi (System Tray + Web Arayüzü)
===================================================================

Kurulum gerektirmez. Bu klasörü doğrudan bilgisayarınıza veya harici bir diske kopyalayabilirsiniz.

Başlatmak için:
  1. Doğrudan "arkvid.exe" dosyasına çift tıklayın (siyah konsol penceresi açılmaz).
  2. Tarayıcınız otomatik olarak http://127.0.0.1:8080 adresinde açılır.
  3. Sağ alttaki Windows bildirim alanında (System Tray) "AV" ikonu görünür:
     - Sol tık: Web arayüzünü yeniden açar.
     - Sağ tık: "Web Arayüzünü Aç", "Arşiv Klasörünü Aç" veya "Çıkış".

Arşiv, Modeller ve Otomatik Güncelleme:
  - İndirilen videolar bu klasördeki "archive\" dizinine kaydedilir.
  - Çevrimdışı AI transkript modelleri (ggml-*.bin) "models\" dizininde saklanır.
  - Yeni sürüm çıktığında web arayüzündeki "Güncelleme var" rozetinden tek tıkla güncellenir.

Komut Satırı Kullanımı (PowerShell / CMD):
  .\arkvid.exe doctor
  .\arkvid.exe update
  .\arkvid.exe add --dir .\archive "https://www.youtube.com/watch?v=VIDEO_ID"
  .\arkvid.exe search --dir .\archive "aranacak kelime"
  .\arkvid.exe verify --dir .\archive
EOF

rm -f "$ZIP_PATH"
(
  cd "$ROOT_DIR/dist"
  zip -rq "$(basename "$ZIP_PATH")" "$(basename "$OUT_DIR")"
)

echo ""
echo "✓ Windows x64 taşınabilir paketi hazır!"
ls -lh "$OUT_DIR" "$TOOLS_DIR" "$ZIP_PATH"
