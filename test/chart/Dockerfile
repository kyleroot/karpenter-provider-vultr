# The fake Vultr API for test/chart. Never published. `make chart-test-images`
# compiles the program first.
FROM gcr.io/distroless/static:nonroot
COPY bin/fakevultr /fakevultr
COPY pkg/vultr/testdata/plans.json /plans.json
USER 65532:65532
ENTRYPOINT ["/fakevultr"]
