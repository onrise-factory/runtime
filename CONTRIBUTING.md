# Contributing

## Contributor License Agreement

Before a pull request can merge, you must sign the CLA via CLA Assistant: https://gist.github.com/tkhieu/8cac8d3ecd1a21d55872debbf2f0577f. This is enforced by the `license/cla` check on every pull request.

## Commits

Use [Conventional Commits](https://www.conventionalcommits.org/) for every commit message. Do not reference AI tools or assistants in commits or pull requests.

## Pull requests

One task, one pull request.

## Standard checks

Every pull request must pass the following checks before it can merge:

```sh
CGO_ENABLED=0 go build ./...
go test ./...
go vet ./...
golangci-lint run
```
