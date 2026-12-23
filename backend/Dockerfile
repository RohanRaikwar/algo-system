# Backend image: builds the services and runs them in one container.
# They share one SQLite data dir, so they must live together (a Railway
# volume can only attach to one service). Redis runs separately.

FROM golang:1.25-bookworm AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
# CGO is required by go-sqlite3.
RUN set -e; for svc in mdengine indengine stratengine analyst exitwatch archiver api_gateway backfill tgsignal llmreader; do \
      CGO_ENABLED=1 go build -trimpath -ldflags="-s -w" -o /out/$svc ./cmd/$svc/; \
    done

FROM debian:bookworm-slim
RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates tzdata tesseract-ocr tesseract-ocr-eng \
 && rm -rf /var/lib/apt/lists/*
ENV TZ=Asia/Kolkata
# Ask DNS for IPv4 and IPv6 one after the other. Some networks drop one of two
# parallel queries and every new connection to Angel then waits the 5s resolver
# timeout (measured 5.1s vs 0.1s). Read by glibc and Go's resolver.
ENV RES_OPTIONS="single-request-reopen"
WORKDIR /app
COPY --from=build /out/ /app/bin/
COPY config/ /app/config/
COPY docker-entrypoint.sh /app/docker-entrypoint.sh
RUN chmod +x /app/docker-entrypoint.sh && mkdir -p /app/data /app/logs /app/.cache
# Instrument master cache on the Railway volume (/app/data), so a restart
# reads it from disk instead of re-downloading the 60s+ file.
ENV INSTRUMENT_MASTER_CACHE_DIR=/app/data/instrument-cache
EXPOSE 9090
ENTRYPOINT ["/app/docker-entrypoint.sh"]
