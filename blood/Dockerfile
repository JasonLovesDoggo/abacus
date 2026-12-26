FROM docker.io/library/debian:13-slim@sha256:a72b4433de1cf7d6bae0c4cee74d0547f58601a643b3375f070c51600d63b6b2 AS build
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates clang-19 curl git lld-19 libc6-dev && rm -rf /var/lib/apt/lists/*
COPY blood/install.sh /tmp/install.sh
RUN sh /tmp/install.sh /opt/blood
ENV BLOOD_JOBS=3 BLOOD_CC=clang-19 PATH="/opt/blood:/usr/lib/llvm-19/bin:${PATH}"
WORKDIR /src/blood
COPY blood/workspace.blood blood/package.lock ./
COPY blood/badge/package.blood badge/
COPY blood/server/package.blood server/
COPY blood/http/package.blood blood/http/prepare.sh blood/http/target.patch http/
RUN ./http/prepare.sh
COPY blood/badge/ badge/
COPY blood/server/ server/
RUN blood build abacus.main -o /abacus

FROM scratch
COPY --from=build /lib/x86_64-linux-gnu/libc.so.6 /lib/x86_64-linux-gnu/libc.so.6
COPY --from=build /lib/x86_64-linux-gnu/ld-linux-x86-64.so.2 /lib64/ld-linux-x86-64.so.2
COPY --from=build /abacus /abacus
COPY assets/ /assets/
COPY blood/http/LICENSE /licenses/blood-http
USER 65532:65532
EXPOSE 8080 9091
ENTRYPOINT ["/abacus"]
