# Security

## Reporting a vulnerability

Please report a suspected vulnerability privately, not in a public issue or pull request. On the repository's page on GitHub, open **Security**, then **Report a vulnerability** ([how it works](https://docs.github.com/en/code-security/security-advisories/guidance-on-reporting-and-writing-information-about-vulnerabilities/privately-reporting-a-security-vulnerability)). Only the maintainers see the report.

Say what an attacker could do and how to reproduce it, and name the commit. Leave out real API keys, kubeconfigs and Terraform state. If a Vultr API key of yours has been exposed, revoke it in the Vultr console first.

This is a community project without a promised response time.

## Which versions get fixes

There is no release yet. Fixes go to the `main` branch.

## What to know when running it

- The controller holds a Vultr API key. [Installation](docs/installation.md) says what that key can reach.
- What the project holds itself to is in [Security and dependencies](policies/security-and-dependencies.md).

A vulnerability in Karpenter's core or in Vultr's services is best reported to those projects directly.
