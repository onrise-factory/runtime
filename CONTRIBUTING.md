# Contributing

## Contributor License Agreement

Read the [ONRISE Factory CLA v1.0](CLA.md). To sign, post this exact comment on your pull request:

> I have read the CLA Document and I hereby sign the CLA

The `cla` check verifies signatures before merge. Each signature is stored with the CLA version you signed.

## Commits

Use [Conventional Commits](https://www.conventionalcommits.org/) for every commit message. Do not reference AI tools or assistants in commits or pull requests.

## Pull requests

One task per pull request.

## Standard checks

Every pull request must pass the following checks before it can merge:

```sh
CGO_ENABLED=0 go build ./...
go test ./...
go vet ./...
golangci-lint run
```
