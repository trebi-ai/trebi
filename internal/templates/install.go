package templates

import "context"

// ConnectionTypes lists the connections that a workspace sees: type to the
// sorted slugs. An empty workspace id means the global scope.
type ConnectionTypes interface {
	ConnectionTypes(ctx context.Context, workspaceID string) (map[string][]string, error)
}

// SecretValues gives the stored secret values of this machine. Only the
// export scan reads them.
type SecretValues interface {
	Values(ctx context.Context) ([]string, error)
}

// Sources are the services that the sharing code of the templates service
// needs. A nil field turns its feature off.
type Sources struct {
	Connections ConnectionTypes
	Secrets     SecretValues
}

// WithSources sets the sources. Call it once, before the first use.
func (s *Service) WithSources(c Sources) *Service {
	s.src = c
	return s
}
