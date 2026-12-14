ARG MODEL_ID=sentence-transformers/all-MiniLM-L6-v2

# Server binary
FROM golang:1.26-bookworm AS server
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -o /out/balise ./cmd/balise

# Model weights, fetched into the cache directory rembed reads (REMBED_CACHE)
FROM golang:1.26-bookworm AS model
ARG MODEL_ID
ENV REMBED_CACHE=/opt/models MODEL_ID=${MODEL_ID}
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
RUN mkdir -p cmd/prefetch /opt/models \
 && printf '%s\n' \
    'package main' \
    'import ("os"; "github.com/rostamlabs/rembed")' \
    'func main() {' \
    '  e, err := rembed.Load(os.Getenv("MODEL_ID"))' \
    '  if err != nil { panic(err) }' \
    '  e.Close()' \
    '}' > cmd/prefetch/main.go \
 && go run ./cmd/prefetch \
 && d="/opt/models/$(echo "${MODEL_ID}" | sed 's#/#--#')" \
 && for f in config.json model.safetensors tokenizer_config.json vocab.txt; do test -s "$d/$f" || { echo "missing $d/$f" >&2; exit 1; }; done \
 && chmod -R a+rX /opt/models

# Web UI
FROM node:22-bookworm-slim AS web
WORKDIR /web
COPY web/package.json web/package-lock.json ./
RUN npm ci
COPY web/ ./
RUN npm run build

FROM debian:bookworm-slim
RUN apt-get update \
 && apt-get install -y --no-install-recommends git openssh-client ca-certificates \
 && rm -rf /var/lib/apt/lists/* \
 && useradd --uid 65532 --create-home --home-dir /home/nonroot --shell /usr/sbin/nologin nonroot \
 && mkdir -p /vault \
 && chown 65532:65532 /vault

COPY --from=server /out/balise /usr/local/bin/balise
COPY --from=web /web/dist /srv/web
COPY --from=model /opt/models /opt/models

# Do not override BALISE_EMBED_MODEL: the bare model id makes rembed call huggingface.co on every load.
ENV REMBED_CACHE=/opt/models HOME=/home/nonroot \
    BALISE_EMBED_MODEL=/opt/models/sentence-transformers--all-MiniLM-L6-v2 \
    BALISE_WEB_DIR=/srv/web
USER 65532:65532
# The cache writes its files owner-only; fail the build if the runtime user cannot read the model.
RUN test -r "$BALISE_EMBED_MODEL/config.json" && test -r "$BALISE_EMBED_MODEL/model.safetensors"
EXPOSE 8080
ENTRYPOINT ["balise"]
