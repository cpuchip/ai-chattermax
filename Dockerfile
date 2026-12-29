# syntax=docker/dockerfile:1

ARG VOICE=1

# --- voice assets stage (off when --build-arg VOICE=0) ---
FROM alpine:3.24 AS voice-0
RUN mkdir -p /voice

FROM alpine:3.24 AS voice-1
RUN mkdir -p /voice/m/onnx
# Runtime: @huggingface/transformers@3.8.1 (Apache-2.0) + onnxruntime-web (MIT)
ADD --checksum=sha256:aa5002b70e789798da263f5f99c62bd3e8fcd0c119258a493c40c180648365fa \
  https://cdn.jsdelivr.net/npm/@huggingface/transformers@3.8.1/dist/transformers.min.js \
  /voice/transformers.min.js
ADD --checksum=sha256:08fb86ec433c78bfb032c5d84a68b8e8e5a8d81268fa39e24314179a5767a5b9 \
  https://cdn.jsdelivr.net/npm/@huggingface/transformers@3.8.1/dist/ort-wasm-simd-threaded.jsep.mjs \
  /voice/ort-wasm-simd-threaded.jsep.mjs
ADD --checksum=sha256:c46655e8a94afc45338d4cb2b840475f88e5012d524509916e505079c00bfa39 \
  https://cdn.jsdelivr.net/npm/@huggingface/transformers@3.8.1/dist/ort-wasm-simd-threaded.jsep.wasm \
  /voice/ort-wasm-simd-threaded.jsep.wasm
# Model: onnx-community/moonshine-base-ONNX @ b1e9b6aae3c3c7298f10c3798393fdf38e8fbbad (MIT, English, q8)
ADD --checksum=sha256:fab7241d1e9fc6c2370c4c6dfb5da79bb54d67ed9ab6b507ac51d29d2abe01d1 \
  https://huggingface.co/onnx-community/moonshine-base-ONNX/resolve/b1e9b6aae3c3c7298f10c3798393fdf38e8fbbad/config.json \
  /voice/m/config.json
ADD --checksum=sha256:f9b3f711b57be7def2e50a8942f64f36ee0a55fad5b84ff93a687b6c5bcc1d44 \
  https://huggingface.co/onnx-community/moonshine-base-ONNX/resolve/b1e9b6aae3c3c7298f10c3798393fdf38e8fbbad/generation_config.json \
  /voice/m/generation_config.json
ADD --checksum=sha256:fa43a7017ef85cd1d0fba0d9aae77c8adb16990ae6f11115631f41ec5d8aa679 \
  https://huggingface.co/onnx-community/moonshine-base-ONNX/resolve/b1e9b6aae3c3c7298f10c3798393fdf38e8fbbad/preprocessor_config.json \
  /voice/m/preprocessor_config.json
ADD --checksum=sha256:ca3d163bab055381827226140568f3bef7eaac187cebd76878e0b63e9e442356 \
  https://huggingface.co/onnx-community/moonshine-base-ONNX/resolve/b1e9b6aae3c3c7298f10c3798393fdf38e8fbbad/special_tokens_map.json \
  /voice/m/special_tokens_map.json
ADD --checksum=sha256:edaee394565d428ea98a663ae7209cdcfeefc5585c42d7a570ff7c986df2cd15 \
  https://huggingface.co/onnx-community/moonshine-base-ONNX/resolve/b1e9b6aae3c3c7298f10c3798393fdf38e8fbbad/tokenizer_config.json \
  /voice/m/tokenizer_config.json
ADD --checksum=sha256:7b913404bdd039af4756783218af4440bc07fb7d6d8258d677e34f95b3ec416f \
  https://huggingface.co/onnx-community/moonshine-base-ONNX/resolve/b1e9b6aae3c3c7298f10c3798393fdf38e8fbbad/tokenizer.json \
  /voice/m/tokenizer.json
ADD --checksum=sha256:1dd9ab0a7f987113d30affcba5a068d11c8f90fa0223caa3e491ade431ad9751 \
  https://huggingface.co/onnx-community/moonshine-base-ONNX/resolve/b1e9b6aae3c3c7298f10c3798393fdf38e8fbbad/onnx/encoder_model_quantized.onnx \
  /voice/m/onnx/encoder_model_quantized.onnx
ADD --checksum=sha256:cc9f3cd6698a369c6008b41aa60aa3fb3322e7f03c9bdf19d8e6b7200afca4f3 \
  https://huggingface.co/onnx-community/moonshine-base-ONNX/resolve/b1e9b6aae3c3c7298f10c3798393fdf38e8fbbad/onnx/decoder_model_merged_quantized.onnx \
  /voice/m/onnx/decoder_model_merged_quantized.onnx
RUN for f in \
      /voice/transformers.min.js \
      /voice/ort-wasm-simd-threaded.jsep.mjs \
      /voice/ort-wasm-simd-threaded.jsep.wasm \
      /voice/m/config.json \
      /voice/m/generation_config.json \
      /voice/m/preprocessor_config.json \
      /voice/m/special_tokens_map.json \
      /voice/m/tokenizer_config.json \
      /voice/m/tokenizer.json; do \
      gzip -9 -k "$f"; \
      if [ "$(wc -c < "$f.gz")" -ge "$(wc -c < "$f")" ]; then rm -f "$f.gz"; fi; \
    done && chmod -R a+rX /voice

FROM voice-${VOICE} AS voice-assets

# --- frontend build stage ---
FROM node:22-alpine AS node-build
WORKDIR /src/frontend
COPY frontend/package*.json ./
RUN npm ci
COPY frontend/ ./
RUN npm run build

# --- Go build stage ---
FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=node-build /src/frontend/dist ./frontend/dist
# CACHEBUST: Dokploy/buildkit has served a stale `go build` layer despite source
# changes (a backend deploy silently ran the old binary). Bump this value to
# force a fresh compile when a backend change must land.
ARG CACHEBUST=release-gray-room-mended-2-2026-12-29
RUN echo "cachebust ${CACHEBUST}" && CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /chattermax ./cmd/server

# --- runtime stage ---
FROM alpine:3.24
RUN apk add --no-cache ca-certificates wget && adduser -D -u 10001 app \
  && mkdir -p /data/files /opt/chattermax/voice && chown -R app:app /data/files
COPY --from=build /chattermax /usr/local/bin/chattermax
COPY --from=voice-assets /voice /opt/chattermax/voice
USER app
ENV PORT=8080
ENV VOICE_DIR=/opt/chattermax/voice
EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=3s --start-period=5s \
  CMD wget -qO- http://127.0.0.1:8080/healthz >/dev/null 2>&1 || exit 1
ENTRYPOINT ["/usr/local/bin/chattermax"]
