// Package events defines the source github trigger vocabulary and durable event
// delivery. The supported events are issue_opened, issue_labeled, and
// issue_comment_created. issue_opened and issue_labeled accept filter keys
// label, title, and author; issue_comment_created accepts author and body.
// Supplied filter keys combine with AND. A missing key is a wildcard.
// For issue_opened, label matches any current issue label. For issue_labeled,
// label matches the newly added label. The first sighting of an issue is
// classified issue_opened; a later sighting with a new label is classified
// issue_labeled. An issue can start at most one run, regardless of labels.
package events
