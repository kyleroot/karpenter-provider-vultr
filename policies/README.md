# Policies

What this project holds itself to. Read the relevant one before changing the thing it covers, and change the policy in the same commit when a decision changes.

## The project

| Policy | Covers |
|---|---|
| [Testing](testing.md) | Which kind of test each change needs, and the rules for runs against a real VKE cluster |
| [Security and dependencies](security-and-dependencies.md) | Secrets, known vulnerabilities, pinned tools, dependency updates |
| [Compatibility and API stability](compatibility-and-api-stability.md) | Karpenter and Kubernetes versions, what may change in `v1alpha1`, how claims about VKE are stated |
| [Release stages](releases.md) | What alpha and beta mean, and what has to hold before each |

## The documentation site

| Policy | Covers |
|---|---|
| [Principles](site/principles.md) | What the site is for and how it should look |
| [Accessibility](site/accessibility.md) | WCAG 2.2 AA: contrast, structure, keyboard, reflow |
| [Standards and correctness](site/standards-and-correctness.md) | Valid markup, metadata, links that work |
| [Performance and privacy](site/performance-and-privacy.md) | No scripts, nothing loaded from elsewhere, size budgets |

## How they are enforced

| Command | Checks | Runs in CI |
|---|---|---|
| `make verify` | Generated code and CRDs are current; vet; chart lint; the chart's image tag and notices | Every change |
| `make test` | Unit, property and integration tests | Every change, on each Kubernetes minor version VKE offers |
| `make fuzz` | The input parsers | Every change |
| `make chart-test` | The chart installs on a local cluster and the controller keeps running, against a fake Vultr API | Every change |
| `make alerts-check` | The example alert rules are valid and fire when they should, on made-up series | Every change |
| `make e2e-lint` | The live scenarios are well formed | Every change |
| `make vuln` | Known vulnerabilities in code this project calls | Every change, and daily |
| `make docs-check` | The site policies, as far as a machine can check them | Every change to the docs, the site or a policy |
| `make docs-check-links` | The same, and that every external link answers | By hand; it needs the network |

Each policy says which of its rules are checked by a command and which need a person.
