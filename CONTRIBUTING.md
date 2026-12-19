# Contributing

## Contributor License Agreement

Read the [ONRISE Factory CLA v1.0](CLA.md). Sign it from your own GitHub account, on a pull request you opened, in one of two ways.

1. **Checkbox**: the pull request template starts with this line:

   ```
   - [ ] I have read the CLA Document and I hereby sign the CLA
   ```

   Tick it yourself, so that it reads `- [x] I have read the CLA Document and I hereby sign the CLA` (`[X]` also counts). Clicking the checkbox in GitHub's rendered description does exactly that. It counts in two cases:

   - you open the pull request with the line already ticked, or
   - you edit the description yourself and your edit turns the unticked line into the ticked one. Before your edit, the description must contain the unticked line and no ticked one. Your edit must add the tick. Uncovering a tick that was already in the text, for example by deleting a comment or code fence around it, does not count.

   The line only counts when GitHub shows it as a real checkbox, and only in this exact form:

   - It is a line of its own, written exactly as above: no indentation, nothing before `-` or after `CLA`, not even a space, and single spaces inside.
   - It is not inside a code block, inline code, an HTML comment (`<!-- -->`), a raw HTML block (such as `<details>` without a blank line after it) or a `$$` math block.
   - The next line is blank, another top-level `-`, `*` or `+` list item, or the end of the description.

   A box ticked by anyone else, a maintainer for example, never counts. Neither does an edit of yours that leaves a box someone else ticked in place. To sign, untick the box and save, then tick it and save again. Other people's edits to the rest of the description don't stop your own tick from counting.
2. **Comment**: post a new comment on your pull request whose entire text is exactly this sentence:

   ```
   I have read the CLA Document and I hereby sign the CLA
   ```

   It must match exactly: same capitalization, no spaces before or after, no punctuation, no quotes or code formatting. The only extra allowed is one line break at the very end, which some clients add. It must be a new comment. Editing an existing comment into the sentence does not sign.

The `cla` commit status on your pull request's head commit shows whether the CLA is signed. Its **Details** link points back to this section. The status updates by itself when you push, edit the description or comment, and when a pull request is opened, closed or reopened. The check does not post comments.

Every run of the check re-evaluates every open pull request from live state. To make it run again, comment `recheck` on your pull request. Any comment on the pull request re-runs it; `recheck` is just the conventional one.

A run either finishes completely or marks every commit it identified `error` and fails. Those are the head commits of every open pull request it saw, plus the commits of the event that started it. A run fails if it cannot read or write something it needs: the signatures store, the list of open pull requests, the triggering pull request, a page of comments, a signature, or a commit status. It also fails if the `record` job before it failed. So one failing run can turn every open pull request's status to `error` at once. The next run that finishes sets them right again. Comment `recheck` when:

- the status is `error` and its description ends in "comment recheck to retry", for example "could not read the signatures store" or "could not list open pull requests". A signing comment of yours that is still there and unedited is picked up on the next run.
- the status looks stale, for example after a GitHub outage.

If the status says "could not record a signature; sign again", the check saw you sign but could not save it. Sign again: post the sentence as a new comment, or untick and re-tick the box. `recheck` alone recovers an unedited signing comment, but never a ticked box.

GitHub keeps at most 1000 statuses per commit for one status name. The check only writes a status when it changes, so a commit normally gets very few. If a commit ever reaches the limit, GitHub rejects every further `cla` status on it, `error` included. The check then fails and names that commit in its log. The status stays where it was, and the pull request's author has to push a new commit, which starts with a fresh count.

Once the check has recorded your signature it is permanent. It covers every pull request you open, and later edits or deletions of the comment or description don't undo it.

The `cla` status is also red if another open pull request points at the exact same commit (the same head SHA) as yours and its author has not signed. The status description names the unsigned author. Only they can fix it, by signing on their own pull request.

The workflow runs three jobs: `record` saves your signature when you sign, `reconcile` sets the `cla` status, and `audit` runs after a merge. A newer `reconcile` run replaces a queued one, and GitHub then shows the older one as cancelled. That is expected: the newer run re-evaluates everything. After a pull request is merged, `audit` checks its author's signature again. If the author has neither signed nor been exempted, or the check can't tell, it opens an issue labelled `cla-violation` for maintainers, and that run fails.

Signatures are recorded in the private `onrise-factory/cla-signatures` repository, at `signatures/v1.0/cla.json`, one entry per contributor. Each entry holds your GitHub login and numeric id, the signing method (`comment` or `checkbox`), the CLA version, the repository and pull request number, a timestamp, and a pointer to the evidence. For a comment, that is the comment's id and URL. For a checkbox, it is the pull request URL, whether you ticked on opening or by an edit, and the id of the workflow run that recorded it. Neither the description nor the comment text is stored. Entries written earlier by CLA Assistant Lite keep its format. If any entry is malformed, the check stops trusting the whole file: every run marks every pull request `error`, and every merge by an author who is not exempted opens a `cla-violation` issue, until a maintainer fixes the file.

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
