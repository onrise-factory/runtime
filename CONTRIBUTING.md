# Contributing

## Contributor License Agreement

Read the [ONRISE Factory CLA v1.0](CLA.md). Sign it either way:

1. **Checkbox** — tick the box in your pull request's description (it's in the template): `- [ ] I have read the CLA Document and I hereby sign the CLA`. Only you, the pull request's author, can sign this way; a maintainer ticking it on your behalf does not count.
2. **Comment** — post this exact sentence as a comment on your pull request, from your own account:

   > I have read the CLA Document and I hereby sign the CLA

The `cla` check on your pull request's head commit verifies your signature before merge, and updates automatically when you tick the box or post the comment — no new push needed. If it's red, a bot comment on the pull request explains both ways to sign. If the check failed to record your signature (for example it stayed red right after you signed), tick the box again or post the sentence as a comment again — the check rescans your pull request's comments on every run, so a retry recovers it. You can also comment `recheck` to force a fresh check without re-signing — useful if the check looks stuck red even though you (and everyone else sharing your commit) have already signed.

The `cla` check is also red if another open pull request happens to point at the exact same commit (the same head SHA) as yours and its author has not signed — the bot comment will name that pull request instead of asking you to sign again; it needs to be the other pull request's author who signs.

Signatures are recorded in the private `onrise-factory/cla-signatures` repository, at `signatures/v1.0/cla.json`, one entry per contributor: GitHub login and numeric id, signing method, CLA version, the repository and pull request, a timestamp, and the pull request or comment text that was the signature.

The `cla` check only ever looks at the pull request's author. It does not check co-authors or other commit authors on the branch. If you are contributing on someone else's behalf, or as a co-author, you must sign separately — either by opening your own pull request, or by the email method in [CLA Section 13](CLA.md#13-signing-records-and-personal-data) (delivering a signed copy of the signature block to hieu@onrise.agency).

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
