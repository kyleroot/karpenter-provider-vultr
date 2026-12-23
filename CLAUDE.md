# karpenter-provider-vultr

A Karpenter cloud provider for Vultr Kubernetes Engine (VKE), in Go. Started 2026-11-29. **Meant to be a full open-source project on GitHub** (Apache-2.0, `github.com/kyleroot/karpenter-provider-vultr`; GitHub-native, not mirrored from sourcehut; code todos in its GitHub Issues once Kyle OKs opening them): no private data in any tracked file, including this one.

## Start with
- `docs/design.md`: the approved design, milestones, live-spike checklist and risks. Keep it current when a decision changes.
- `README.md`: public summary and status.

## Decisions (Kyle, 2026-11-29)
- Target managed VKE through node pools, one pool per NodeClaim. Raw instances on self-managed clusters are out of scope for now.
- Built on `sigs.k8s.io/karpenter` v1.15.3 (bumped from v1.15.2 on 2026-12-23; upcoming core changes tracked in `docs/upstream-watch.md`). The Vultr API client is the project's own (`pkg/vultr`), not govultr.
- Testing rules (detailed in `docs/development.md`): unit tests for concrete behaviours/edge cases/regressions; property-based tests with `pgregory.net/rapid` are required for every new feature (and state-machine properties for retry/crash/failure flows); Go native fuzz tests (`make fuzz`) are required for every external/untrusted input parser or boundary (JSON, headers, env vars, CRD strings, ID/quantity parsers); integration specs in `test/integration/` for Karpenter core interactions; Chainsaw scenarios in `test/e2e/` for VKE-specific behaviour (validated with `make e2e-lint`).
- CRD API group: `karpenter.ksroot.com` (not a `vultr.com` name, since the project is not Vultr's).
- Develop against the fake Vultr API in `pkg/fake/`. A live test on VKE passed on 2026-11-30, and the live suite had its first run on 2026-12-22 (results in `docs/design.md`); live runs use the throwaway cluster in `hack/test-cluster`, with the controller run locally (see `docs/development.md`).
- Open work is in the GitHub issues. Docs are the Markdown pages in `docs/`, built into a Hugo site from `website/` with `make docs` (Kyle prefers Hugo, 2026-11-30). Published with GitHub Pages at https://kyleroot.github.io/karpenter-provider-vultr/ by the `docs` workflow on every push to main that touches `docs/` or `website/` (enabled 2026-12-23; the site is public although the repo is still private).
- **Docs site aesthetic (Kyle, 2026-11-30):** an open source project site of 2000 to 2005 (banner, breadcrumb strip, left navigation column, bar headings, small sans-serif on white, in the manner of the Apache project sites of the time), built with **modern semantic HTML and CSS and current accessibility practice**: skip link, landmarks, `aria-current`, visible focus, WCAG AA contrast, rem sizing, one column on phones, no scripts. The project's own layouts and stylesheet (`website/layouts`, `website/assets/css/site.css`), no theme. Keep both halves when changing anything.

## Models to read
- `kubernetes-sigs/karpenter` (`kwok/` is the minimal wiring reference; `pkg/cloudprovider/types.go` is the interface).
- Pool-per-node providers: `no-inspi/karpenter-scaleway`, `nikmmd/karpenter-doks`. Shared pools: `linode/karpenter-provider-linode`. Small clean layout: `exoscale/karpenter-provider-exoscale`.
- `crob1140/karpenter-provider-vultr` is an earlier Vultr provider for self-managed clusters. This project shares no code with it; keep it that way, and speak of it and of every other project courteously in anything tracked here (Kyle, 2026-11-30: the repo is to be published).

## Rules
- Umbrella rules apply (`../CLAUDE.md`). The GitHub repo is private for now. Standing OK (Kyle, 2026-11-29) to commit and push to it without asking. Ask before changing its visibility, or opening issues or pull requests anywhere.
- Anything that spends money on Vultr (clusters, pools, instances) needs Kyle's OK each time.
- Never commit an API key. Reference material goes in the gitignored `library/`; scratch work in the session scratchpad.
