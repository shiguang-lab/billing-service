FROM golang:1.26-alpine AS builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -ldflags="-s -w" -o /out/billing-service ./cmd/billing-service

FROM alpine:3.21
RUN apk add --no-cache ca-certificates tzdata
COPY --from=builder /out/billing-service /usr/local/bin/billing-service
EXPOSE 8085
ENTRYPOINT ["/usr/local/bin/billing-service"]
