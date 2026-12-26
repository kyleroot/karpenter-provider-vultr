# Contributing

Issues and pull requests are welcome. Report a suspected vulnerability privately, as [SECURITY.md](SECURITY.md) says.

## Building and testing

You need the Go release named in `go.mod` or later (Go fetches it by itself) and Python 3. No Vultr account is needed: the tests run against a fake of Vultr's API.

```sh
make build    # the controller, into bin/
make test     # unit, property and integration tests
make verify   # generated files are current; vet; chart checks
```

[Development](docs/development.md) lists every command and explains how the project is tested.

## What a pull request needs

1. `make verify` and `make test` pass. Also run `make fuzz` if a parser changed, `make e2e-lint` if a live scenario changed, `make vuln` if a dependency changed, and `make docs-check` if the documentation, the site or a policy changed.
2. Tests come with the change: unit tests for a change in behaviour, property tests for a new feature, a fuzz target for a parser of outside input. The [testing policy](policies/testing.md) has the details.
3. The page in `docs/` that describes what you changed is updated in the same commit.
4. A statement about how VKE behaves says when and how it was established. "Not yet tested" is a good answer.
5. No API key, kubeconfig or Terraform state is in a commit, an issue or a log.

The other rules are in [`policies/`](policies/README.md). Read the one that covers what you are changing.

You are not expected to run the live tests. They create a real cluster and cost money, so the maintainer runs them.

## Licence

Contributions are made under the [Apache License 2.0](LICENSE). If you hold the copyright in your first contribution, add yourself to [AUTHORS](AUTHORS); if your employer does, add the employer.
