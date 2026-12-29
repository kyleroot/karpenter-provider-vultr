# Builds the controller image. CI builds it on every change; the "image"
# workflow publishes it for every push to main and for version tags.
FROM golang:1.27@sha256:3e9fdd830830e9c6005d172aefd8a14aa1fd193c9975c6cb244b7810173f6d1a AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY pkg ./pkg
COPY hack/licenses.sh ./hack/
RUN hack/licenses.sh /licenses
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /controller ./cmd/controller

FROM gcr.io/distroless/static:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5
COPY --from=build /controller /controller
COPY --from=build /licenses /licenses
COPY LICENSE NOTICE /licenses/karpenter-provider-vultr/
USER 65532:65532
ENTRYPOINT ["/controller"]
