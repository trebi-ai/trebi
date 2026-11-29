package connectors

import (
	"context"
	"slices"

	"github.com/trebi-ai/trebi/internal/connectors/manifest"
	"github.com/trebi-ai/trebi/internal/connectors/protocol"
	"github.com/trebi-ai/trebi/internal/secrets"
)

// SecretProvider adapts the connection secrets calls to the secrets service.
type SecretProvider struct{ svc *Service }

// SecretProvider returns the adapter of the secret sources.
func (s *Service) SecretProvider() *SecretProvider { return &SecretProvider{svc: s} }

// Sources lists the connections that have a secrets block, with their state.
func (p *SecretProvider) Sources(_ context.Context) ([]secrets.Source, error) {
	var out []secrets.Source
	for _, c := range p.svc.snapshot() {
		r, err := p.svc.Resolve(c.ID, "")
		if err != nil || r.Manifest.Secrets == nil {
			continue
		}
		sec := r.Manifest.Secrets
		ttl := sec.CacheSeconds()
		if c.SecretCacheTTL != nil {
			ttl = *c.SecretCacheTTL
		}
		src := secrets.Source{
			ID:           c.ID,
			Title:        r.Title,
			Kind:         secrets.KindConnector,
			Connector:    c.Type,
			Version:      r.Version,
			State:        p.state(c.ID),
			Fields:       slices.Clone(sec.Fields),
			HasFolders:   sec.Folders,
			Folders:      slices.Clone(c.SecretFolders),
			CacheSeconds: ttl,
			Actions:      map[string]string{},
		}
		for name, st := range c.SecretActions {
			src.Actions[name] = string(st)
		}
		if src.HasFolders && len(src.Folders) == 0 && src.State == secrets.StateReady {
			src.State, src.Reason = secrets.StateLogin, secrets.ReasonPickFolders
		}
		out = append(out, src)
	}
	return out, nil
}

// Resolve reads the values of refs from one source.
func (p *SecretProvider) Resolve(ctx context.Context, source string, refs []string) (map[string]string, []string, error) {
	res, err := p.svc.SecretsResolve(ctx, source, refs)
	if err != nil {
		return nil, nil, err
	}
	return res.Values, res.Missing, nil
}

// List lists the items of one source.
func (p *SecretProvider) List(ctx context.Context, source string, f secrets.ItemFilter) (secrets.ItemPage, error) {
	pg, err := p.svc.SecretsList(ctx, source, protocol.SecretsListParams{Query: f.Query, Folder: f.Folder, Page: f.Page, Limit: f.Limit})
	if err != nil {
		return secrets.ItemPage{}, err
	}
	out := secrets.ItemPage{Total: pg.Total, Next: pg.Next}
	for _, it := range pg.Items {
		out.Items = append(out.Items, secrets.SourceItem{Ref: it.Ref, Name: it.Name, Folder: it.Folder, Fields: it.Fields})
	}
	return out, nil
}

// Set makes an item and returns its ref.
func (p *SecretProvider) Set(ctx context.Context, source, folder, name, field string, v secrets.Secret) (string, error) {
	it, err := p.svc.SecretsSet(ctx, source, protocol.SecretsSetParams{Folder: folder, Name: name, Field: field, Value: string(v)})
	if err != nil {
		return "", err
	}
	ref := it.Ref
	if field != "" {
		ref += "#" + field
	}
	return ref, nil
}

// Update changes the value of one ref.
func (p *SecretProvider) Update(ctx context.Context, source, ref string, v secrets.Secret) error {
	_, err := p.svc.SecretsUpdate(ctx, source, protocol.SecretsUpdateParams{Ref: ref, Value: string(v)})
	return err
}

// Delete removes one ref.
func (p *SecretProvider) Delete(ctx context.Context, source, ref string) error {
	return p.svc.SecretsDelete(ctx, source, protocol.SecretsDeleteParams{Ref: ref})
}

// SetActions replaces the action states of a source.
func (p *SecretProvider) SetActions(ctx context.Context, source string, actions map[string]string) error {
	return p.mutate(ctx, source, func(c *Connection) {
		c.SecretActions = nil
		if len(actions) == 0 {
			return
		}
		c.SecretActions = map[string]manifest.OpState{}
		for k, v := range actions {
			c.SecretActions[k] = manifest.OpState(v)
		}
	})
}

// SetFolders replaces the folder list of a source.
func (p *SecretProvider) SetFolders(ctx context.Context, source string, folders []string) error {
	return p.mutate(ctx, source, func(c *Connection) { c.SecretFolders = slices.Clone(folders) })
}

// state maps the adapter status to a source state.
func (p *SecretProvider) state(id string) secrets.SourceState {
	st := p.svc.AuthState(id)
	switch st.State {
	case protocol.StateConnected:
		return secrets.StateReady
	case protocol.StateAuthRequired:
		if st.Reason == protocol.ReasonLocked {
			return secrets.StateLocked
		}
		return secrets.StateLogin
	}
	return secrets.StateStopped
}

// mutate changes the connection file of a source.
func (p *SecretProvider) mutate(ctx context.Context, source string, fn func(*Connection)) error {
	svc := p.svc
	if err := svc.GuardMutate(source); err != nil {
		return err
	}
	svc.writeMu.Lock()
	defer svc.writeMu.Unlock()
	old, err := svc.Lookup(source)
	if err != nil {
		return err
	}
	c := old.clone()
	fn(&c)
	return svc.commit(ctx, c, &old, nil)
}
