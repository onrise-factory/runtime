# Contributing

## Contributor License Agreement

Sign the [ONRISE Factory CLA v1.0](CLA.md) once for all onrise-factory repositories. Follow the link in the CLA Assistant bot’s comment on your pull request, sign in with GitHub and click “I agree”.

[CLA Assistant](https://cla-assistant.io) checks every commit author on the pull request. The required `license/cla` check stays pending or fails until every author has signed. If everyone has signed and the status is stale, click **recheck** in the bot’s comment.

For a corporate or paper signature, contact hieu@onrise.agency ([Section 13](CLA.md#13-signing-records-and-personal-data), method 3).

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
