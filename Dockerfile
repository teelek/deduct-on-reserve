FROM golang:1.22-alpine AS build
WORKDIR /src
RUN apk add --no-cache git ca-certificates
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /poc-redis .

FROM alpine:3.20
RUN apk add --no-cache ca-certificates
WORKDIR /app
COPY --from=build /poc-redis .
EXPOSE 8080
ENV HTTP_ADDR=:8080
ENV REDIS_ADDR=redis:6379
CMD ["./poc-redis"]
