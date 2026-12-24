package registry

import (
	"context"
	"errors"
	"io"
	"net/http"

	"github.com/kaddieorg/kaddie/pkg/tools/api"
	"github.com/kaddieorg/kaddie/pkg/tools/egress"
	"github.com/kaddieorg/kaddie/pkg/tools/oauth"
)

// maxDrainBytes is how much of a 401's body is read so that its connection
// can be used again.
const maxDrainBytes = 4 << 10

// Sender sends one source's requests with the source's credential. It is the
// only way a source type reaches its source.
type Sender struct {
	source string
	client *egress.Client
	creds  *Credentials
	// tokens is set for auth type oauth2.
	tokens *oauth.Tokens
}

// Do sets the credential on a copy of req and sends it through the source's
// egress client. With oauth2, a 401 gets one new token and one more attempt,
// so a body must be one that GetBody can give again. It fails with
// SourceUnavailable when the credential can't be read or the token endpoint
// gives no token, and otherwise as egress.Client.Do does.
func (s *Sender) Do(req *http.Request) (*http.Response, error) {
	ctx := req.Context()
	out := req.Clone(ctx)
	if err := s.creds.apply(out.Header); err != nil {
		return nil, err
	}
	if s.tokens == nil {
		return s.client.Do(out)
	}
	if req.Body != nil && req.Body != http.NoBody && req.GetBody == nil {
		return nil, errors.New("registry: the request body can't be sent a second time")
	}
	token, err := s.tokens.Get(ctx)
	if err != nil {
		return nil, s.noToken(err)
	}
	out.Header.Set("Authorization", "Bearer "+token.Value)
	resp, err := s.client.Do(out)
	if err != nil || resp.StatusCode != http.StatusUnauthorized {
		return resp, err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxDrainBytes))
	_ = resp.Body.Close()
	if token, err = s.tokens.Refresh(ctx, token); err != nil {
		return nil, s.noToken(err)
	}
	again := out.Clone(ctx)
	if req.GetBody != nil {
		if again.Body, err = req.GetBody(); err != nil {
			return nil, err
		}
	}
	again.Header.Set("Authorization", "Bearer "+token.Value)
	return s.client.Do(again)
}

// noToken maps what a wait for a token ended with. A deadline that passed
// while waiting is the token endpoint's doing, so it reads as one.
func (s *Sender) noToken(err error) error {
	switch {
	case errors.Is(err, context.Canceled):
		return err
	case errors.Is(err, oauth.ErrNoCredential):
		reason := s.creds.Reason()
		if reason == "" {
			reason = api.AvailSecretNotMounted
		}
		return sourceUnavailable(s.source, reason)
	}
	return tokenUnavailable(s.source)
}

// tokenUnavailable is the error of a call to an oauth2 source that has no
// token. The model reads it, so it says in plain words what is wrong, and it
// holds nothing the token endpoint sent.
func tokenUnavailable(source string) *api.Error {
	e := api.NewError(api.ReasonSourceUnavailable, "kaddie-tools could not get an access token for source "+source+
		" from its token endpoint, so its tools don't work until that recovers")
	e.Details = map[string]any{"reason": api.AvailTokenRequestFailed}
	return e
}
