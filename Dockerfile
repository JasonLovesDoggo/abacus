
# Build stage
FROM golang:1.25 AS builder
WORKDIR /src
COPY . .
RUN go mod download
RUN CGO_ENABLED=0 GOOS=linux go build -o ./abacus -tags=jsoniter
# For the city map in Grafana. Abacus runs fine without it, so a failed download must not stop a deploy.
RUN go run ./cmd/places || echo "No city data, cities will not be counted"

# Run stage

FROM scratch

LABEL maintainer="Jason Cameron abacus@jasoncameron.dev"
LABEL version="1.6.0"
LABEL description="This is a simple countAPI service written in Go."


COPY --from=builder /src/abacus /abacus
COPY --from=builder /src/assets /assets
EXPOSE 8080
ENV GIN_MODE=release
CMD ["/abacus"]

