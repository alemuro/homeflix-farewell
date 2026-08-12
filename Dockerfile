# --- build stage (runs on the build platform, cross-compiles per target arch) ---
FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS build
ARG TARGETOS
ARG TARGETARCH
WORKDIR /src
COPY go.mod ./
COPY *.go ./
COPY web/ web/
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /farewell .

# --- runtime: scratch (tiny, no shell, no tooling) ---
FROM scratch
COPY --from=build /farewell /farewell
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
ENV PORT=3000
EXPOSE 3000
USER 65534:65534
ENTRYPOINT ["/farewell"]
