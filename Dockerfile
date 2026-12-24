FROM golang:1.27.5-alpine AS build

WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .

RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/server ./cmd/server

FROM alpine:3.20

RUN apk add --no-cache ca-certificates \
    && adduser -D -H -u 10001 app \
    && mkdir -p /app/data \
    && chown app:app /app/data

USER app
WORKDIR /app

COPY --from=build /out/server /app/server

ENV PORT=8080 \
    DB_PATH=/app/data/shortener.db

VOLUME /app/data

EXPOSE 8080

ENTRYPOINT ["/app/server"]
