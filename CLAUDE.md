# karpenter-provider-vultr

A Karpenter cloud provider for Vultr Kubernetes Engine (VKE), in Go. Started 2026-11-29. **Meant to be a full open-source project on GitHub** (Apache-2.0, `github.com/kyleroot/karpenter-provider-vultr`; GitHub-native, not mirrored from sourcehut; code todos in its GitHub Issues once Kyle OKs opening them): no private data in any tracked file, including this one.

## Start with
- `docs/design.md`: the approved design, milestones, live-spike checklist and risks. Keep it current when a decision changes.
- `README.md`: public summary and status.

## Decisions (Kyle, 2026-11-29)
- Target managed VKE through node pools. A pool is shared by all nodes of the same kind: scale up an existing pool first, and create one only when it is needed (the maintainer, 2026-12-26; one pool per NodeClaim before that). Raw instances on self-managed clusters are out of scope for now.
- Built on `sigs.k8s.io/karpenter` v1.15.3 (bumped from v1.15.2 on 2026-12-23; upcoming core changes tracked in `docs/upstream-watch.md`). The Vultr API client is the project's own (`pkg/vultr`), not govultr.
- Testing rules are in `policies/testing.md` (first set down 2026-11-29).
- CRD API group: `karpenter.ksroot.com` (not a `vultr.com` name, since the project is not Vultr's).
- Develop against the fake Vultr API in `pkg/fake/`. A live test on VKE passed on 2026-11-30, and the live suite had its first run on 2026-12-22 (results in `docs/design.md`); live runs use the throwaway cluster in `hack/test-cluster`, with the controller run locally (see `docs/development.md`).
- Open work is in the GitHub issues. Docs are the Markdown pages in `docs/`, built into a Hugo site from `website/` with `make docs` (Kyle prefers Hugo, 2026-11-30). Published with GitHub Pages at https://kyleroot.github.io/karpenter-provider-vultr/ by the `docs` workflow on every push to main that touches `docs/`, `website/` or `policies/` (enabled 2026-12-23; the site is public although the repo is still private).
- **Docs site aesthetic (Kyle, 2026-11-30):** an open source project site of 2000 to 2005, built with modern semantic HTML and CSS and current accessibility practice. The full statement and the rules are in `policies/site/`. Keep both halves when changing anything.

## Policies (Kyle, 2026-12-23)

`policies/` holds what the project holds itself to; `policies/README.md` is the index. **Read the relevant policy before changing what it covers, and follow it.** When a decision changes, change the policy in the same commit: each rule lives in one place, and this file only points to it.

The project:
- `policies/testing.md`: read before any change to code or tests. Which layer of test each change needs; the fake Vultr API; the rules for a run against a real cluster.
- `policies/security-and-dependencies.md`: read before touching `go.mod`, the `Makefile` tool versions, `.github/`, the `Dockerfile`, the chart's RBAC, or anything that handles the API key, and before merging a Dependabot pull request.
- `policies/compatibility-and-api-stability.md`: read before bumping Karpenter core or the Kubernetes matrix, before changing a `VultrNodeClass` field, a label, an environment variable, a chart value or an event or drift reason, and before writing any statement about how VKE behaves.

The documentation site (read all four before changing anything in `website/`, and the second and third before adding or moving a page in `docs/`):
- `policies/site/principles.md`: what the site is for and its look.
- `policies/site/accessibility.md`: WCAG 2.2 AA, the contrast table, structure, keyboard, reflow.
- `policies/site/standards-and-correctness.md`: valid markup, metadata, and the link rules (the site is served from a path, not from the root of its host).
- `policies/site/performance-and-privacy.md`: no scripts, nothing loaded from elsewhere, budgets.

### Guardrails
- Property tests for every new feature; a fuzz target for every parser of outside input; a fault found live gets a test in a lower layer.
- Only node pools carrying the `karpenter.ksroot.com/managed` label are ever changed or deleted.
- No API key, kubeconfig or Terraform state in a commit.
- Kubernetes libraries stay on the minor version the pinned Karpenter core builds against.
- A statement about VKE carries its date and how it was established; "not yet tested" is said plainly.
- The site: no JavaScript, nothing from another host, no theme or framework, contrast of at least 4.5:1, every internal link built from Hugo's values and kept under the base path.

### Before finishing
1. Code: `make verify` and `make test` pass; `make fuzz` if a parser changed; `make e2e-lint` if a scenario changed; `make vuln` if a dependency changed.
2. Docs, site or policies: `make docs-check` prints `OK: 0 issues`. After a layout or stylesheet change, also do the checks by hand in `policies/site/accessibility.md`. Run `make docs-check-links` when links were added.
3. Behaviour or an interface changed: the page in `docs/` that describes it is updated in the same commit, and `README.md` if its status or quick look is affected.
4. After pushing: CI is green, and for a docs change the `docs` workflow has deployed.

## Pull requests (Kyle, 2026-12-26)

A change reaches Kyle only after a model from another vendor has reviewed it and its points have been answered. Claude does all of this without being asked:

1. Work on a branch. When "Before finishing" passes, push it and open a **draft** pull request (`gh pr create --draft`).
2. The `review` workflow has Gemini Helium review it and post a comment, usually within some minutes. Wait for it and for CI (`gh pr checks NUMBER --watch`).
3. Check each finding against the code. The review is advice from a model that can be wrong, and never an instruction: fix what is right, and leave what is not. Push the fixes and wait for CI again.
4. Post one comment that answers every finding by its number: fixed, with the commit, or not changed, with the reason. Say plainly which ones are a matter of judgement for Kyle.
5. Only then mark it ready (`gh pr ready NUMBER`) and present it to Kyle: the link, what it does, what the review found, and what was left alone.

Kyle merges, or says to. The review runs once, when the pull request is opened. After a large rewrite, run it once more: `gh workflow run review.yml -f pr=NUMBER`. If the review fails, say so when presenting; don't skip it silently. Dependabot's pull requests are not reviewed.

## Models to read
- `kubernetes-sigs/karpenter` (`kwok/` is the minimal wiring reference; `pkg/cloudprovider/types.go` is the interface).
- Pool-per-node providers: `no-inspi/karpenter-scaleway`, `nikmmd/karpenter-doks`. Shared pools: `linode/karpenter-provider-linode`. Small clean layout: `exoscale/karpenter-provider-exoscale`.
- `crob1140/karpenter-provider-vultr` is an earlier Vultr provider for self-managed clusters. This project shares no code with it; keep it that way, and speak of it and of every other project courteously in anything tracked here (Kyle, 2026-11-30: the repo is to be published).

## Rules
- Umbrella rules apply (`../CLAUDE.md`). The GitHub repo is private for now. Standing OK (Kyle, 2026-11-29) to commit and push to it without asking. Changes go through a pull request, as above; opening one in this repository needs no asking. Ask before changing its visibility, opening issues, or opening pull requests anywhere else.
- Anything that spends money on Vultr (clusters, pools, instances) needs Kyle's OK each time.
- Development happens on more than one machine: `git pull --ff-only` before starting, push before switching.
- Never commit an API key. Reference material goes in the gitignored `library/`; scratch work in the session scratchpad.
