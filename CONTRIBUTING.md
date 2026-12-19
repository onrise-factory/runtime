# Contributing

## Contributor License Agreement

Read the [ONRISE Factory CLA v1.0](CLA.md). Sign it from your own GitHub account, on a pull request you opened, in one of two ways:

1. **Checkbox**: tick the box in your pull request's description (it's in the template): `- [ ] I have read the CLA Document and I hereby sign the CLA`. Tick it when you open the pull request, or later by editing the description yourself. What counts is your own action: opening the pull request with the box ticked, or your own edit that turns an unticked box into a ticked one. Leave it ticked until the `cla` status turns green.

   A box ticked by anyone else (a maintainer, say) never counts. Neither does an edit of yours that leaves someone else's tick in place: untick the box and save, then tick it and save again. Other people's edits to the rest of the description don't stop your own tick from counting.
2. **Comment**: post a new comment on your pull request whose whole text is this exact sentence:

   > I have read the CLA Document and I hereby sign the CLA

   It must be a new comment. Editing an existing comment into the sentence does not sign.

The `cla` commit status on your pull request's head commit shows whether the CLA is signed. It updates by itself when you push, edit the description or comment, and when a pull request is opened, closed or reopened. When it says you haven't signed, the check usually also leaves a comment on the pull request explaining how; the status is what counts, not the comment.

Every run of the check re-evaluates every open pull request from live state. To make it run again, comment `recheck` on your pull request. Any comment on the pull request re-runs it; `recheck` is just the conventional one. Use it when:

- the status is `error` and its description ends in "comment recheck to retry", for example "could not read the signatures store" or "could not list open pull requests". The check could not finish. A signing comment of yours that is still there and unedited is picked up on the next run.
- the status looks stale, for example after a GitHub outage.

If the status says "could not record a signature; sign again", the check saw you sign but could not save it. Sign again: post the sentence as a new comment, or untick and re-tick the box. `recheck` alone recovers an unedited signing comment, but never a ticked box.

Once the check has recorded your signature it is permanent. It covers every pull request you open, and later edits or deletions of the comment or description don't undo it.

The `cla` status is also red if another open pull request points at the exact same commit (the same head SHA) as yours and its author has not signed. The check's comment on your pull request then names that pull request instead of asking you to sign again; its own author needs to sign.

The workflow runs three jobs: `record` saves your signature when you sign, `reconcile` sets the `cla` status, and `audit` runs after a merge. A newer `reconcile` run replaces a queued one, and GitHub then shows the older one as cancelled. That is expected: the newer run re-evaluates everything. After a pull request is merged, `audit` checks its author's signature again. If the author has neither signed nor been exempted, or the check can't tell, it opens an issue labelled `cla-violation` for maintainers and that run fails.

Signatures are recorded in the private `onrise-factory/cla-signatures` repository, at `signatures/v1.0/cla.json`, one entry per contributor: GitHub login and numeric id, signing method, CLA version, the repository and pull request, a timestamp, and the evidence. For a checkbox that is the description text, the pull request URL and whether it was ticked on opening or by an edit; for a comment, the comment text, id and URL.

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
