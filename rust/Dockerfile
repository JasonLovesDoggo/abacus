# Build from the repository root: docker build -f rust/Dockerfile .
FROM rust:1.88-alpine AS builder
RUN apk add --no-cache musl-dev cmake make perl
WORKDIR /src/rust
ARG CARGO_BUILD_JOBS
COPY rust/Cargo.toml rust/Cargo.lock ./
COPY rust/src src
COPY assets ../assets
# A static binary with the fonts, icons and CA certificates built in.
RUN cargo build --release --locked && strip target/release/abacus

FROM scratch
COPY --from=builder /src/rust/target/release/abacus /abacus
EXPOSE 8080
CMD ["/abacus"]
