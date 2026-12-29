# Image of Gwaihir: the static binary, CA certificates and time zones, and no
# shell.
#
#   docker build -t gwaihir .
#   docker run -p 127.0.0.1:3000:3000 -v gwaihir-data:/data gwaihir
#
# VERSION, COMMIT and DATE can be given with --build-arg.

# golang:1.26.12-trixie
FROM --platform=$BUILDPLATFORM golang:1.26.12-trixie@sha256:b2c8c53becd3d01a624909c470eb30447fd04bbdd6785b24dfc6ec9842f73045 AS build

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
# The notices are built into the program.
COPY notices.go LICENSE THIRD_PARTY_NOTICES.md ./
COPY cmd ./cmd
COPY internal ./internal
COPY packaging/healthcheck ./packaging/healthcheck

ARG TARGETOS TARGETARCH TARGETVARIANT
ARG VERSION=dev
ARG COMMIT=unknown
ARG DATE=unknown
# timetzdata puts the time zones into the binary.
RUN export CGO_ENABLED=0 GOOS="$TARGETOS" GOARCH="$TARGETARCH" GOARM="${TARGETVARIANT#v}" \
	&& go build -trimpath -tags timetzdata \
		-ldflags "-s -w -X main.version=$VERSION -X main.commit=$COMMIT -X main.date=$DATE" \
		-o /out/gwaihir ./cmd/gwaihir \
	&& go build -trimpath -ldflags "-s -w" -o /out/healthcheck ./packaging/healthcheck \
	&& mkdir -m 0700 /out/data \
	&& mkdir -m 1777 /out/tmp

FROM scratch
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build /out/gwaihir /out/healthcheck /usr/local/bin/
COPY --from=build /out/tmp /tmp
COPY --from=build --chown=65532:65532 /out/data /data
COPY LICENSE THIRD_PARTY_NOTICES.md /usr/share/doc/gwaihir/

LABEL org.opencontainers.image.title="Gwaihir" \
	org.opencontainers.image.source="https://github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server"

USER 65532:65532
VOLUME ["/data"]
EXPOSE 3000
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
	CMD ["/usr/local/bin/healthcheck"]
ENTRYPOINT ["/usr/local/bin/gwaihir"]
# Inside the container it listens on every address. Choose what reaches it with
# the port mapping.
CMD ["serve", "--data", "/data", "--listen", "0.0.0.0:3000"]
