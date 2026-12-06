FROM node:24-alpine AS frontend-builder
WORKDIR /web
COPY web/package.json web/package-lock.json* ./
RUN npm ci || npm install
COPY web/ .
RUN npm run build

FROM golang:1.25-alpine AS builder

WORKDIR /app

# Copy go mod and sum files
COPY go.mod go.sum ./
RUN go mod download

# Copy source code and embed freshly built frontend
COPY . .
RUN rm -rf internal/api/web_dist && mkdir -p internal/api/web_dist
COPY --from=frontend-builder /web/dist ./internal/api/web_dist

# Build the application
RUN CGO_ENABLED=0 GOOS=linux go build -o /app/server ./cmd/server

FROM alpine:latest

RUN apk --no-cache add ca-certificates

WORKDIR /root/

# Copy the pre-built binary file and config from previous stages
COPY --from=builder /app/server .
COPY --from=builder /app/config.yaml .
COPY --from=frontend-builder /web/dist ./web/dist

# Expose DNS port and API port
EXPOSE 53/udp
EXPOSE 8080/tcp

# Force Go garbage collector to aggressively return memory to OS
ENV GOMEMLIMIT=100MiB
ENV UBLOCKDNS_API_ADDR=0.0.0.0:8080

CMD ["./server", "config.yaml"]
