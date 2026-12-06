# arkvid — Çevrimdışı Video Arşivleme ve Bilgi Koruma Sistemi

`arkvid`, internet erişiminin kesildiği senaryolarda bile hayati bilgi içeren videoları (ilk aşamada YouTube, modüler adaptör yapısıyla diğer platformlara genişleyebilir) **evrensel MP4 (H.264 + AAC)** formatında, **metadata, bölümler, çoklu dil altyazılar**, **çevrimdışı AI transkript (`whisper.cpp`)** ve **SHA-256 bütünlük özetleriyle** birlikte uzun ömürlü biçimde arşivlemek için tasarlanmış çevrimdışı öncelikli bir Go uygulamasıdır.

## Proje Yapısı

```text
.
├── kodlar/      # Go kaynak kodları, SQLite FTS5, yt-dlp/whisper.cpp motorları ve gömülü Web UI
├── devops/      # build-native-mac.sh, Dockerfile, docker-compose.yml, Makefile
├── bin/         # Kendi kendine yeten native macOS paketi (arkvid + tools/*)
├── README.md    # Proje dokümantasyonu
└── run          # Tek komutla başlatma, durdurma ve yönetim betiği
```

## Hızlı Başlangıç (Native macOS — Apple Metal GPU, Sıfır Docker)

`./run start` ilk çalıştırmada `bin/arkvid` ile birlikte tüm bağımlılıkları (`whisper-cli` Apple Metal GPU destekli, `yt-dlp`, `deno`, `ffmpeg`, `ffprobe`) kendi `bin/tools/` klasörü içine kurar. Sistemde Homebrew veya Docker gerektirmez; `bin/`, `archive/` ve `models/` klasörlerini başka bir Mac'e kopyalayarak doğrudan çalıştırabilirsin.

```bash
# Native paketi hazırla ve başlat
./run start

# Web arayüzü: http://127.0.0.1:8080

# Durum ve gömülü araç denetimi
./run status

# Tekil video, oynatma listesi veya kanal indir
./run add "https://www.youtube.com/watch?v=VIDEO_ID"

# Çevrimdışı tam metin arama (altyazı + metadata)
./run search "su arıtma"

# SHA-256 bütünlük doğrulama / diskten kurtarma
./run verify
./run reindex

# Canlı loglar ve durdurma
./run logs
./run stop
```

### Harici Disk Kullanımı
```bash
ARKVID_ARCHIVE_DIR=/Volumes/HariciDisk/arkvid-archive ./run start
```

### Uygulama İçi Güncelleme (GitHub Releases)
* Web arayüzünde **Bütünlük & Sistem → Yazılım Güncelleme** bölümünden (veya yeni sürüm çıktığında altbilgide beliren **`Güncelleme var`** rozetinden) tek tıkla SHA-256 doğrulamalı güncelleme yapılabilir.
* Komut satırından: `./run update` (sadece kontrol: `./run update --check`).
* Yeni bir sürüm yayınlamak için git etiketi atmanız yeterlidir (`git tag v0.4.0 && git push origin v0.4.0`); GitHub Actions macOS/Linux/Windows ikili dosyalarını ve `SHA256SUMS` özetlerini otomatik yayınlar.

### Docker Modu (Linux / Sunucu / İsteğe Bağlı)
```bash
./run docker start
./run docker stop
```
