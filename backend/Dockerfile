FROM golang:1.27.3-alpine AS build
WORKDIR /src
COPY backend/go.mod backend/go.sum ./
RUN go mod download
COPY backend/ ./
RUN CGO_ENABLED=0 go build -trimpath -o /out/server ./cmd/server && \
    CGO_ENABLED=0 go build -trimpath -o /out/migrate ./cmd/migrate && \
	    CGO_ENABLED=0 go build -trimpath -o /out/migrate-media ./cmd/migrate-media && \
    CGO_ENABLED=0 go build -trimpath -o /out/bootstrap ./cmd/bootstrap

FROM alpine:3.22
RUN apk add --no-cache ca-certificates tzdata && \
    addgroup -g 10001 gallery && adduser -D -u 10001 -G gallery gallery && \
    mkdir -p /data/media && chown -R gallery:gallery /data
WORKDIR /app
COPY --from=build /out/ /app/
COPY backend/internal/ai/lexicon/ /app/licenses/ldnoobw/
USER gallery
EXPOSE 8080
CMD ["/app/server", "-addr", "0.0.0.0:8080", "-db", "/data/gallery.db", "-media", "/data/media", "-secrets", "/data/secrets.json"]
