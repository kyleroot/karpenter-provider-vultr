# Security and dependencies

## Secrets

- **No Vultr API key, kubeconfig or Terraform state in a commit, ever**, nor in an issue, a log pasted into one, or a test fixture. A kubeconfig and Terraform state hold a cluster's admin credentials.
- A key is passed in the environment, per command. It is not written to a file in the checkout and not printed.
- Recorded API responses used as test data are checked for ids, addresses and tokens before they are committed.
- If a key is exposed, it is revoked in the Vultr console first; cleaning the history comes second.

## What the provider is trusted with

Unless an access policy limits its user, a Vultr API key gives access to the whole account, not to one cluster. Vultr's documentation (read 2026-12-26) says a policy can name one cluster; this has not yet been tested with the controller ([#53](https://github.com/kyleroot/karpenter-provider-vultr/issues/53)). So the project:

- says so plainly in the user documentation ([Installation](../docs/installation.md), [Operations](../docs/operations.md));
- takes the key from a Secret, and never logs it or puts it in an event or a status field;
- sends the key only over HTTPS, and only to Vultr's API. A test can name another address (`VULTR_API_URL`), which must be `https` as well; there is no exception, and the controller logs it;
- changes or deletes only node pools that carry its own `karpenter.ksroot.com/managed` label. This rule has state-machine property tests and is not relaxed.

## Known vulnerabilities

- `make vuln` runs [govulncheck](https://go.dev/doc/security/vuln/), which reports advisories that reach code this project actually calls. It passes before a change is merged.
- CI runs it on every change and once a day, since advisories are published without any change here.
- A finding in the Go standard library is fixed by raising the `go` line in `go.mod` to a release that has the fix. Dependabot does not do this; it is done by hand, and `README.md` and `docs/development.md` are updated to match.
- A finding in a module is fixed by raising that module, also when it is an indirect one.

## Dependencies

- **Few.** A new direct dependency needs a reason that the standard library or an existing dependency does not meet. The Vultr API client is the project's own (`pkg/vultr`) for this reason.
- **Pinned.** Tools run with `go run` carry an exact version in the `Makefile`. The Hugo version is pinned in the `docs` workflow. GitHub Actions are pinned to a full commit, with the version in a comment beside it.
- **Kubernetes libraries follow Karpenter core.** `k8s.io/*` and `sigs.k8s.io/controller-runtime` stay on the minor version the pinned `sigs.k8s.io/karpenter` builds against; a newer minor does not compile. They move when core moves. Dependabot is configured to leave them alone (`.github/dependabot.yml`).
- **Updates are proposed weekly by Dependabot** for Go modules, GitHub Actions and the image base. One is merged when:
  1. `ci` and `vuln` are green on it, after a rebase if `main` has moved;
  2. its release notes have been read, and anything beyond fixes and additions has been looked at in the code;
  3. for an action that CI does not exercise (publishing the image, deploying the site, the live suite), the notes show no change in what the workflow uses.
- A bump of Karpenter core is also recorded in [Compatibility](../docs/compatibility.md); see [Compatibility and API stability](compatibility-and-api-stability.md).

## The image and the chart

- The image is built from `Dockerfile` onto a distroless base, and runs as a non-root user.
- The `image` workflow publishes it, on a push to `main`, on a version tag, or when started by hand; never for a pull request. It is the only workflow that may write packages. An image tagged only `sha-` is for testing and is not a release. A version tag `v1.2.3` publishes the image tag `v1.2.3`, which is what the chart of that `appVersion` asks for; `make verify` checks that the two agree. On a version tag it publishes the chart as well, once the image is there: see [Making a release](releases.md#making-a-release).
- The workflows that build the image keep the event that started them out of the log, the build record and the image: it holds names, email addresses and the text of the pull request. This is why the image has no provenance attestation.
- The image carries the licence and notice files of everything compiled into it, in `/licenses` (`hack/licenses.sh`), and the chart carries `LICENSE` and `NOTICE`. `NOTICE` holds the notice of the pinned Karpenter release; `make verify` fails when it is out of date.
- The Go release that builds the image should not be older than the one in `go.mod`.
- The chart is adapted from Karpenter's own. Changes that widen what the controller may do (RBAC rules, host access, privileges) are called out in the commit message.

## The automated review

The `review` workflow sends the change under review, and the files around it, to Google's Gemini API.

- The model can only read files in the checkout: no shell, no writing, no network. What it may do is set in `.github/review/opencode.json`, which is taken from `main` and not from the change.
- The job that holds the Gemini key cannot write to GitHub; the job that posts the comment has no key.
- It runs only for branches of this repository. Do not change its trigger to `pull_request_target`, which would hand the key to a fork's change.

## Reporting a vulnerability

Privately, as [SECURITY.md](https://github.com/kyleroot/karpenter-provider-vultr/blob/main/SECURITY.md) says, not in a public issue. It relies on GitHub's private vulnerability reporting, which was turned on when the repository became public (2026-12-27).
