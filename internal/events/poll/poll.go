package poll

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/events"
	"github.com/onrise-factory/runtime/internal/github"
)

// Clock supplies time and cancellable waits to polling.
type Clock interface {
	Now() time.Time
	Wait(context.Context, time.Duration) error
}
type realClock struct{}

func (realClock) Now() time.Time { return time.Now() }
func (realClock) Wait(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// Config describes one repository's polling source.
type Config struct {
	Owner, Repo string
	Triggers    []events.Trigger
	Interval    time.Duration
	Clock       Clock
}

// Poller implements core.EventSource.
type Poller struct {
	client   *github.Client
	store    *events.Store
	cfg      Config
	clock    Clock
	nextAt   time.Time
	delay    time.Duration
	lowReset time.Time
}

// New validates the interval and constructs a poller.
func New(client *github.Client, store *events.Store, cfg Config) (*Poller, error) {
	if client == nil || store == nil || cfg.Owner == "" || cfg.Repo == "" {
		return nil, fmt.Errorf("events: incomplete poll configuration")
	}
	if cfg.Interval == 0 {
		cfg.Interval = 45 * time.Second
	}
	if cfg.Interval < 30*time.Second || cfg.Interval > 60*time.Second {
		return nil, fmt.Errorf("events: poll_interval must be 30s through 60s")
	}
	clock := cfg.Clock
	if clock == nil {
		clock = realClock{}
	}
	return &Poller{client: client, store: store, cfg: cfg, clock: clock, delay: cfg.Interval}, nil
}

// Next returns the oldest pending delivery, polling as needed.
func (p *Poller) Next(ctx context.Context) (core.Event, core.DeliveryToken, error) {
	for {
		e, t, err := p.store.Pending(ctx)
		if err == nil {
			return e, t, nil
		}
		if !errors.Is(err, core.ErrNotFound) {
			return core.Event{}, "", err
		}
		if err := ctx.Err(); err != nil {
			return core.Event{}, "", err
		}
		if wait := p.nextAt.Sub(p.clock.Now()); wait > 0 {
			if err := p.clock.Wait(ctx, wait); err != nil {
				return core.Event{}, "", err
			}
		}
		if err := p.poll(ctx); err != nil {
			var rate *github.RateLimitError
			if errors.As(err, &rate) {
				p.nextAt = rate.Reset
				if !p.nextAt.After(p.clock.Now()) {
					p.nextAt = p.clock.Now().Add(p.cfg.Interval)
				}
				continue
			}
			return core.Event{}, "", err
		}
		p.nextAt = p.clock.Now().Add(p.delay)
		if !p.lowReset.IsZero() && p.lowReset.Before(p.nextAt) && p.lowReset.After(p.clock.Now()) {
			p.nextAt = p.lowReset
		}
	}
}

func (p *Poller) adjust(remaining, limit int, reset time.Time) {
	if !p.lowReset.IsZero() && !p.clock.Now().Before(p.lowReset) {
		p.delay = p.cfg.Interval
		p.lowReset = time.Time{}
		return
	}
	if limit > 0 && remaining*10 < limit {
		p.delay = 2 * p.cfg.Interval
		if !reset.IsZero() {
			p.lowReset = reset
		}
	}
}

// Ack marks a delivery handled.
func (p *Poller) Ack(ctx context.Context, token core.DeliveryToken) error {
	return p.store.Ack(ctx, token)
}

func (p *Poller) matches(kind string, fields map[string]string) bool {
	for _, trigger := range p.cfg.Triggers {
		if trigger.Event == kind && events.Match(trigger, fields) {
			return true
		}
	}
	return false
}

func (p *Poller) poll(ctx context.Context) error {
	repo := p.cfg.Owner + "/" + p.cfg.Repo
	key := "issues:" + repo
	since, etag, err := p.store.Cursor(key)
	if err != nil {
		return err
	}
	page, err := p.client.ListIssues(ctx, p.cfg.Owner, p.cfg.Repo, since, etag)
	if err != nil {
		return err
	}
	p.adjust(page.Remaining, page.Limit, page.Reset)
	if !page.NotModified {
		latest := since
		for _, issue := range page.Items {
			if issue.UpdatedAt.After(latest) {
				latest = issue.UpdatedAt
			}
			if issue.IsPullRequest {
				continue
			}
			first, newLabels, err := p.store.ObserveIssue(repo, issue.Number, issue.Labels)
			if err != nil {
				return err
			}
			fields := map[string]string{"label": strings.Join(issue.Labels, "\n"), "title": issue.Title, "author": issue.Author}
			kind := events.IssueOpened
			if !first {
				kind = events.IssueLabeled
			}
			matched := first && p.matches(kind, fields)
			if !first {
				for _, label := range newLabels {
					fields["label"] = label
					if p.matches(kind, fields) {
						matched = true
						break
					}
				}
			}
			if !matched {
				continue
			}
			updated := issue.UpdatedAt.UTC().Format(time.RFC3339Nano)
			if _, err := p.store.Enqueue(core.Event{Kind: kind, Repo: repo, ID: strconv.Itoa(issue.Number)}, events.SourceGitHub, fmt.Sprintf("%s#%d", repo, issue.Number), kind, updated, true); err != nil {
				return err
			}
		}
		if latest.IsZero() {
			latest = p.clock.Now()
		}
		if page.ETag == "" {
			page.ETag = etag
		}
		if err := p.store.SaveCursor(key, latest, page.ETag); err != nil {
			return err
		}
	}
	prs, err := p.store.Tracked(p.cfg.Owner, p.cfg.Repo)
	if err != nil {
		return err
	}
	for _, pr := range prs {
		key := fmt.Sprintf("comments:%s#%d", repo, pr.Number)
		since, etag, err := p.store.Cursor(key)
		if err != nil {
			return err
		}
		page, err := p.client.ListComments(ctx, p.cfg.Owner, p.cfg.Repo, pr.Number, since, etag)
		if err != nil {
			return err
		}
		p.adjust(page.Remaining, page.Limit, page.Reset)
		if page.NotModified {
			continue
		}
		latest := since
		for _, comment := range page.Items {
			when := comment.UpdatedAt
			if when.IsZero() {
				when = comment.CreatedAt
			}
			if when.After(latest) {
				latest = when
			}
			if !p.matches(events.IssueCommentCreated, map[string]string{"author": comment.AuthorLogin, "body": comment.Body}) {
				continue
			}
			id := strconv.FormatInt(comment.ID, 10)
			if _, err := p.store.Enqueue(core.Event{Kind: events.IssueCommentCreated, Repo: repo, ID: id}, events.SourceGitHub, repo+"#"+id, events.IssueCommentCreated, when.UTC().Format(time.RFC3339Nano), false); err != nil {
				return err
			}
		}
		if latest.IsZero() {
			latest = p.clock.Now()
		}
		if page.ETag == "" {
			page.ETag = etag
		}
		if err := p.store.SaveCursor(key, latest, page.ETag); err != nil {
			return err
		}
	}
	return nil
}
