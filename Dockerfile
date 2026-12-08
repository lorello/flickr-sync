# Immagine di flickr-sync per Docker Swarm (stack in homelab-swarm/flickr-sync).
# Segreti: file KEY=valore montato come secret swarm, letto con --env-file.
# Stato in /state (cartella Syncthing agenti-state), foto locali in sola lettura
# allo stesso percorso di eboshi (files.json e i casi usano percorsi assoluti).
FROM golang:1.22-bookworm AS build
WORKDIR /src
COPY go.mod ./
COPY . .
RUN go test ./... \
 && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/flickr-sync ./cmd/flickr-sync

FROM debian:bookworm-slim
RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates tzdata \
 && rm -rf /var/lib/apt/lists/*
COPY --from=build /out/flickr-sync /usr/local/bin/flickr-sync
ENV TZ=Europe/Rome HOME=/tmp
USER 1001:1001
ENTRYPOINT ["/usr/local/bin/flickr-sync", "--env-file=/run/secrets/flickr_sync_env", "--root=/state", "--source=/home/lorello/Inbox/Pixello DCIM", "--journal-dir=/journals"]
CMD ["scan"]
