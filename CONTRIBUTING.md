# Contributing

## Contributor License Agreement

Every commit author on a pull request must sign the [ONRISE Factory CLA v1.0](CLA.md). Follow the link in the CLA Assistant bot’s comment on your pull request, sign in with GitHub and click “I agree”. Posting a comment does not sign the CLA; use the bot’s link ([Section 13](CLA.md#13-signing-records-and-personal-data), method 2).

Whether one signature also covers other onrise-factory repositories depends on how CLA Assistant is set up for them. If the bot asks you to sign again, follow its link. CLA Assistant also asks you to sign again whenever the CLA text changes.

[CLA Assistant](https://cla-assistant.io) checks the GitHub account of every commit author on the pull request. Make sure the email address in your commits is linked to your GitHub account, otherwise the commit shows as “not a GitHub user” and the check cannot pass. The required `license/cla` check stays pending until every author has signed. If everyone has signed and the status is stale, click **recheck** in the bot’s comment.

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
