// Package github wraps the GitHub REST API surface PetFolio needs.
//
// Version 1 authenticates with a fine-grained personal access token, which the
// spec allows for local development (§8.2); production would use a GitHub App.
// The token is held in memory only and is never written to Neo4j or logs (§29.3).
package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	gh "github.com/google/go-github/v75/github"
)

// Client is a thin, purpose-built wrapper over the GitHub API.
type Client struct {
	api *gh.Client
}

// Repository is the subset of GitHub repository metadata the registry stores.
type Repository struct {
	GitHubID      int64
	Owner         string
	Name          string
	FullName      string
	Private       bool
	Visibility    string
	DefaultBranch string
	CloneURL      string
}

// Errors callers branch on. Per spec §28.2, the first three are permanent and
// must not be retried; anything else is treated as transient.
var (
	ErrNotFound     = errors.New("repository not found or not visible to this token")
	ErrUnauthorized = errors.New("github credentials rejected")
	ErrForbidden    = errors.New("github access forbidden for this repository")
)

// New builds a client authenticated with the given token.
func New(token string) *Client {
	return &Client{
		api: gh.NewClient(&http.Client{Timeout: 30 * time.Second}).WithAuthToken(token),
	}
}

// GetRepository resolves owner/name to the metadata the registry needs.
//
// The returned GitHubID is the stable numeric repository ID, which is what
// PetFolio keys identity on — owner and name both change over a repo's life
// (spec §12.2).
func (c *Client) GetRepository(ctx context.Context, owner, name string) (*Repository, error) {
	repo, resp, err := c.api.Repositories.Get(ctx, owner, name)
	if err != nil {
		return nil, classify(resp, fmt.Errorf("fetching %s/%s: %w", owner, name, err))
	}

	visibility := repo.GetVisibility()
	if visibility == "" {
		// Older API responses omit `visibility`; derive it from `private`.
		if repo.GetPrivate() {
			visibility = "private"
		} else {
			visibility = "public"
		}
	}

	return &Repository{
		GitHubID:      repo.GetID(),
		Owner:         repo.GetOwner().GetLogin(),
		Name:          repo.GetName(),
		FullName:      repo.GetFullName(),
		Private:       repo.GetPrivate(),
		Visibility:    visibility,
		DefaultBranch: repo.GetDefaultBranch(),
		CloneURL:      repo.GetCloneURL(),
	}, nil
}

// BranchHead returns the current tip commit SHA of a branch. This is the
// "current remote head" that reconciliation compares against (spec §9.7).
func (c *Client) BranchHead(ctx context.Context, owner, name, branch string) (string, error) {
	b, resp, err := c.api.Repositories.GetBranch(ctx, owner, name, branch, 1)
	if err != nil {
		return "", classify(resp, fmt.Errorf("fetching branch %s of %s/%s: %w", branch, owner, name, err))
	}
	return b.GetCommit().GetSHA(), nil
}

// AuthenticatedLogin returns the login the token belongs to. Used at startup to
// verify credentials and to identify the Engineer node (spec §13.2).
func (c *Client) AuthenticatedLogin(ctx context.Context) (string, error) {
	user, resp, err := c.api.Users.Get(ctx, "")
	if err != nil {
		return "", classify(resp, fmt.Errorf("verifying github token: %w", err))
	}
	return user.GetLogin(), nil
}

// classify maps HTTP status onto the permanent-vs-retryable split in §28.2.
func classify(resp *gh.Response, err error) error {
	if resp == nil {
		return err // network-level failure: transient, caller may retry
	}
	switch resp.StatusCode {
	case http.StatusNotFound:
		return fmt.Errorf("%w: %v", ErrNotFound, err)
	case http.StatusUnauthorized:
		return fmt.Errorf("%w: %v", ErrUnauthorized, err)
	case http.StatusForbidden:
		// 403 with a rate-limit body is transient; a plain 403 is not.
		var rle *gh.RateLimitError
		if errors.As(err, &rle) {
			return err
		}
		return fmt.Errorf("%w: %v", ErrForbidden, err)
	default:
		return err
	}
}

// IsPermanent reports whether an error should stop retrying (spec §28.2).
func IsPermanent(err error) bool {
	return errors.Is(err, ErrNotFound) ||
		errors.Is(err, ErrUnauthorized) ||
		errors.Is(err, ErrForbidden)
}
