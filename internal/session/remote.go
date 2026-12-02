package session

import (
	"context"
	"fmt"

	"github.com/pottom/harmos/internal/config"
	"github.com/pottom/harmos/internal/keyring"
	"github.com/pottom/harmos/internal/secret"
	"github.com/pottom/harmos/internal/source/pleasant"
	"github.com/pottom/harmos/internal/vault"
)

// Password returns e's password: from the entry itself, or, for an online
// cache (e.RemoteID set), fetched from the server, which audits each fetch.
// It logs in with the saved web session, or the browser when that is gone
// (waiting is called before the browser opens); a password-auth source uses
// its saved server password. The fetched password is never written anywhere.
func Password(ctx context.Context, cfg *config.Config, e vault.Entry, waiting func()) (secret.Secret, error) {
	if e.RemoteID == "" {
		return e.Password, nil
	}
	p := cfg.Source(e.Source)
	if p == nil || p.Type != config.Pleasant {
		return secret.Secret{}, fmt.Errorf("no Pleasant source %q to fetch the password from", e.Source)
	}
	hc, err := pleasant.NewHTTPClient(p.CABundle)
	if err != nil {
		return secret.Secret{}, err
	}
	c := pleasant.New(p.URL, pleasant.WithHTTPClient(hc))
	if p.Auth == config.AuthBrowser {
		cached, _, _ := keyring.FetchSession(p.Name)
		s, fresh, err := c.LoginBrowser(ctx, cached, waiting)
		if err != nil {
			return secret.Secret{}, err
		}
		if fresh {
			_ = keyring.StoreSession(p.Name, s)
		}
	} else {
		pw, ok, _ := keyring.FetchServer(p.Name)
		if !ok {
			return secret.Secret{}, fmt.Errorf("no server password saved for %q; run `harmos save-password %s`", p.Name, p.Name)
		}
		if err := c.Login(ctx, p.User, pw); err != nil {
			return secret.Secret{}, err
		}
	}
	return c.Password(ctx, e.RemoteID)
}
