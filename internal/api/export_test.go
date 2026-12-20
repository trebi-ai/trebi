package api

import (
	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/moves"
	"github.com/trebi-ai/trebi/internal/toolbed"
)

// SetMoves rebuilds the move service with test options. Call it before the
// first request. As bindMachines does, it gives the move service the apps of
// the server when o names none.
func (s *Server) SetMoves(o moves.Options) {
	if o.Machines == nil {
		o.Machines = s.machines
	}
	if o.Apps == nil && s.apps != nil {
		o.Apps = s.apps
	}
	s.moves.Close()
	s.moves = moves.New(s.st, s.ws, o)
}

// WriteVisorErr is writeVisorErr for the tests of the error codes.
var WriteVisorErr = writeVisorErr

// ErrorFrameForTest is errorFrame for the tests of the error codes.
func (s *Server) ErrorFrameForTest(id string, err error) artifacts.ErrorFrame {
	return s.errorFrame(id, err)
}

// ArtifactService returns the artifact service that the routes use.
func (s *Server) ArtifactService() *artifacts.Service { return s.artifacts }

// SetToolbed rebuilds the toolbed service with test options and the
// services of the server. Call it before the first request.
func (s *Server) SetToolbed(o toolbed.Options) *toolbed.Service {
	s.toolbed = toolbed.New(s.st, o).WithWorkspaces(s.ws).WithRuns(s.runs).WithAlerts(s.alerts).WithConnectors(s.connectors)
	return s.toolbed
}
