# syntax=docker/dockerfile:1

FROM denoland/deno:bin AS deno

FROM debian:bookworm-slim AS whisper-builder
RUN apt-get update && apt-get install -y --no-install-recommends \
      build-essential \
      ca-certificates \
      cmake \
      git \
    && rm -rf /var/lib/apt/lists/*
WORKDIR /src
RUN git clone --depth 1 https://github.com/ggml-org/whisper.cpp.git . \
    && cmake -B build \
         -DCMAKE_BUILD_TYPE=Release \
         -DBUILD_SHARED_LIBS=OFF \
         -DGGML_NATIVE=OFF \
    && cmake --build build --config Release --target whisper-cli -j"$(nproc)"

FROM golang:bookworm AS builder
WORKDIR /src
ENV GOTOOLCHAIN=auto
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/ ./cmd/
COPY internal/ ./internal/
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/arkvid ./cmd/arkvid

FROM debian:bookworm-slim AS runtime
RUN apt-get update && apt-get install -y --no-install-recommends \
      ca-certificates \
      curl \
      ffmpeg \
      libgomp1 \
      python3 \
      tzdata \
    && rm -rf /var/lib/apt/lists/*

# Official Deno binary (YouTube EJS challenge solver for yt-dlp)
COPY --from=deno /deno /usr/local/bin/deno

# Offline speech-to-text engine (whisper.cpp)
COPY --from=whisper-builder /src/build/bin/whisper-cli /usr/local/bin/whisper-cli

# Latest official yt-dlp (architecture-independent zipapp using python3)
RUN curl -fsSL https://github.com/yt-dlp/yt-dlp/releases/latest/download/yt-dlp \
      -o /usr/local/bin/yt-dlp \
    && chmod a+rx /usr/local/bin/yt-dlp

# Static zero-CGO arkvid binary with embedded offline Web UI & SQLite FTS5
COPY --from=builder /out/arkvid /usr/local/bin/arkvid

RUN mkdir -p /archive /config /models

ENV ARKVID_DIR=/archive \
    ARKVID_ADDR=0.0.0.0:8080 \
    ARKVID_COOKIES_FILE=/config/cookies.txt \
    ARKVID_MODELS_DIR=/models

VOLUME ["/archive", "/models"]
EXPOSE 8080

HEALTHCHECK --interval=30s --timeout=5s --start-period=5s --retries=3 \
  CMD curl -fsS http://127.0.0.1:8080/api/stats >/dev/null || exit 1

ENTRYPOINT ["arkvid"]
CMD ["serve"]
