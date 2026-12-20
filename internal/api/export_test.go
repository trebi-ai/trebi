package api

import (
	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/moves"
	"github.com/trebi-ai/trebi/internal/skills"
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
	if o.Usage == nil && s.runs != nil {
		o.Usage = s.runs
	}
	if o.Tools == nil && s.toolbed != nil {
		o.Tools = s.toolbed
	}
	s.moves.Close()
	s.moves = moves.New(s.st, s.ws, o)
}

// SetSkillsForTest binds the skill service, as the daemon does, so that the
// needs check of a move can answer for the skills of this machine.
func (s *Server) SetSkillsForTest(sv *skills.Service) {
	s.skills = sv
	if s.machines != nil {
		s.machines.WithSkills(sv)
	}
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
