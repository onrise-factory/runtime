# Contributing

## Contributor License Agreement

Read the [ONRISE Factory CLA v1.0](CLA.md). Sign it either way:

1. **Checkbox**: tick the box in your pull request's description (it's in the template): `- [ ] I have read the CLA Document and I hereby sign the CLA`. This counts only while you are the only person who has ever edited the description. If anyone else (a maintainer, say) has edited it, the box no longer counts, whoever ticked it; sign by comment instead.
2. **Comment**: post a new comment on your pull request, from your own account, whose whole text is this exact sentence:

   > I have read the CLA Document and I hereby sign the CLA

   Don't edit that comment afterwards. An edited comment never counts, even if you edited it yourself. If you made a mistake, post a new comment.

The `cla` commit status on your pull request's head commit checks your signature before merge. It updates by itself when you push, tick the box, edit the description or post the comment. No new push is needed. If it's red, a bot comment on the pull request explains how to sign.

Every run of the check re-evaluates every open pull request from scratch. To make it run again, comment `recheck` on your pull request. Any new or edited comment re-runs it; `recheck` is just the conventional one. Use it when:

- the status says `error` ("could not read the signatures store", "could not list open pull requests", "could not read signing evidence", "could not record a signature"). The check could not finish, and nothing was lost: your checkbox or comment is still there, so the next run picks it up.
- the status looks stale, for example after a GitHub outage.

`recheck` cannot rescue a signature that no longer qualifies. That covers an edited signing comment, a deleted one, and a ticked box in a description someone else has edited. Post a new signing comment instead.

Once the check has recorded your signature it is permanent. It covers every pull request you open, and later edits or deletions of the comment or description don't undo it.

The `cla` status is also red if another open pull request points at the exact same commit (the same head SHA) as yours and its author has not signed. The bot comment names that pull request instead of asking you to sign again; its own author needs to sign.

The workflow job is named `reconcile`. When a newer run supersedes a queued one, GitHub shows the older `reconcile` run as cancelled. That is expected and does not block merging. Merging is gated on the `cla` commit status only.

Signatures are recorded in the private `onrise-factory/cla-signatures` repository, at `signatures/v1.0/cla.json`, one entry per contributor: GitHub login and numeric id, signing method, CLA version, the repository and pull request, a timestamp, and the evidence. For a checkbox that is the description text and the pull request URL; for a comment, the comment text, id and URL.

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
