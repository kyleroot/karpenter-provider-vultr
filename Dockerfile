# Builds the controller image. CI builds it on every change; the "image"
# workflow publishes it for every push to main and for version tags.
FROM golang:1.27 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY pkg ./pkg
COPY hack/licenses.sh ./hack/
RUN hack/licenses.sh /licenses
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /controller ./cmd/controller

FROM gcr.io/distroless/static:nonroot
COPY --from=build /controller /controller
COPY --from=build /licenses /licenses
COPY LICENSE NOTICE /licenses/karpenter-provider-vultr/
USER 65532:65532
ENTRYPOINT ["/controller"]
