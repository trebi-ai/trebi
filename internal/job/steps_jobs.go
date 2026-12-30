package job

import (
	"fmt"
	"slices"
	"strings"
)

// maxCallDepth bounds how far the cycle check follows the jobs that a called job calls.
const maxCallDepth = 10

// StepJobs finds the job that a Job step calls by its full name, in the
// workspace of the caller. ok is false when the workspace has no such job.
type StepJobs interface {
	StepJob(ref string) (*Job, bool)
}

// ResolveStepRef gives the full name of the job that a Job step calls. A ref
// with no slash is a job of the owner of the caller. A ref with a slash is
// the full name of a job of any agent.
func ResolveStepRef(caller, ref string) string {
	owner := OwnerOf(caller)
	if owner == "" || strings.Contains(ref, "/") {
		return ref
	}
	return owner + "/" + ref
}

// StepJobIssues checks each Job step against the job that it calls, and the
// parts of this job that read it: the inputs of the step, the outputs that
// later steps read, and the job outputs. sj is nil when the other jobs of the
// workspace are not known: it gives no issues.
func (j *Job) StepJobIssues(sj StepJobs) IssueList {
	if sj == nil {
		return nil
	}
	var out IssueList
	for i, s := range j.Steps {
		if s.Type() == StepJob {
			_, issues := j.stepCallIssues(sj, i)
			out = append(out, issues...)
		}
	}
	return append(out, j.calledOutputIssues(j.calledJobs(sj))...)
}

// StepCallIssues is StepJobIssues for the Job step at i alone: the issues of
// that step, of the later steps that read its called job, and of the job
// outputs that no called job gives.
func (j *Job) StepCallIssues(sj StepJobs, i int) IssueList {
	if sj == nil || i < 0 || i >= len(j.Steps) || j.Steps[i].Type() != StepJob {
		return nil
	}
	_, out := j.stepCallIssues(sj, i)
	return append(out, j.calledOutputIssues(j.calledJobs(sj))...)
}

// stepCallIssues checks the Job step at i against its called job, and the
// later steps that read an output of it. It gives the called job, or nil when
// the workspace has none.
func (j *Job) stepCallIssues(sj StepJobs, i int) (*Job, IssueList) {
	s := j.Steps[i]
	at, _ := stepPos(i, s.ID)
	ref := ResolveStepRef(j.Name, s.Job)
	target, ok := sj.StepJob(ref)
	if !ok {
		return nil, IssueList{{Path: at + ".job", Code: CodeStepJobMissing, Severity: SeverityError,
			Message: fmt.Sprintf("no job %s in this workspace.", ref)}}
	}
	if target.ParseError != "" {
		// A job that does not parse declares no step, input, or output that a caller can use.
		return target, IssueList{{Path: at + ".job", Code: CodeStepJobMissing, Severity: SeverityError,
			Message: fmt.Sprintf("%s has an error in its file: %s", ref, strings.SplitN(target.ParseError, "\n", 2)[0])}}
	}
	if target.Name == j.Name {
		return target, IssueList{{Path: at + ".job", Code: CodeStepJobSelf, Severity: SeverityError, Message: "a job cannot call itself."}}
	}
	var out IssueList
	if loop, cyc := callCycle(sj, j.Name, target); cyc {
		out = append(out, Issue{Path: at + ".job", Code: CodeStepJobCycle, Severity: SeverityError,
			Message: fmt.Sprintf("%s calls this job back (%s).", ref, strings.Join(loop, ", "))})
	}
	out = append(out, callInputs(s, target, at)...)
	out = append(out, j.repairCallIssues(sj, i)...)
	for k := i + 1; k < len(j.Steps); k++ {
		if reads := unknownReads(j.Steps[k], s, target); len(reads) > 0 {
			atK, _ := stepPos(k, j.Steps[k].ID)
			for _, r := range reads {
				_, field, part := r.step()
				msg := fmt.Sprintf("%s gives no output %s.", ref, field)
				if _, ok := target.Outputs.Get(field); ok && part == "" {
					msg = fmt.Sprintf("the output %s of %s is not a list.", field, ref)
				} else if ok {
					msg = fmt.Sprintf("the output %s of %s has no %s: only a list has a count.", field, ref, part)
				}
				out = append(out, Issue{Path: joinPath(atK, r.key), Code: CodeStepOutputUnknown, Severity: SeverityError, Message: msg})
			}
		}
	}
	return target, out
}

// repairCallIssues checks the outputs of each repair that the Job step at i
// does, or that another step does for it.
func (j *Job) repairCallIssues(sj StepJobs, i int) IssueList {
	gives := func(s Step) (Outputs, bool) {
		if s.Type() != StepJob {
			return s.Gives(), true
		}
		t, ok := sj.StepJob(ResolveStepRef(j.Name, s.Job))
		if !ok || t.ParseError != "" {
			return nil, false
		}
		return t.Outputs, true
	}
	var out IssueList
	for k, s := range j.Steps {
		target, _, ok := j.Steps.Get(s.Repairs)
		// A Job step that repairs a Job step has its own turn.
		if !ok || k != i && (target.ID != j.Steps[i].ID || s.Type() == StepJob) {
			continue
		}
		have, okHave := gives(s)
		want, okWant := gives(target)
		if !okHave || !okWant {
			continue
		}
		at, _ := stepPos(k, s.ID)
		for _, msg := range have.repairFaults(target.ID, want) {
			out = append(out, Issue{Path: at + ".repairs", Code: CodeStepInvalid, Severity: SeverityError, Message: msg})
		}
	}
	return out
}

// callInputs checks the inputs block of a Job step against the inputs of the
// called job: each input must be one of its inputs, a literal must fit its
// type, and each required input needs a value. at is the path of the step.
func callInputs(s Step, target *Job, at string) IssueList {
	list := target.InputList(false)
	given := map[string]bool{}
	var out IssueList
	for _, in := range s.Inputs {
		given[in.Name] = true
		declared, ok := list.Get(in.Name)
		switch {
		case !ok:
			out = append(out, Issue{Path: at + ".inputs." + in.Name, Code: CodeStepJobInput, Severity: SeverityError,
				Message: fmt.Sprintf("%s has no input %s.", target.Name, in.Name)})
		case !in.Open():
			if _, err := declared.Coerce(in.Value); err != nil {
				out = append(out, Issue{Path: at + ".inputs." + in.Name, Code: CodeStepJobInput, Severity: SeverityError, Message: err.Error()})
			}
		}
	}
	for _, in := range list {
		if in.Required && in.Default == nil && !given[in.Name] {
			out = append(out, Issue{Path: at + ".inputs", Code: CodeStepJobRequired, Severity: SeverityError,
				Message: fmt.Sprintf("%s needs %s.", target.Name, in.Name)})
		}
	}
	return out
}

// unknownReads lists the values that step reads from an output of the Job
// step call, which target does not give: the output, or the count or the
// items of an output that is no list. The status and the exit of a step are not outputs.
func unknownReads(step, call Step, target *Job) []valueRef {
	var out []valueRef
	refs, _ := step.refs()
	for _, r := range refs {
		id, field, part := r.step()
		if r.scope != "steps" || r.key == "repairs" || id != call.ID || r.readsState() {
			continue
		}
		if target.Outputs.readFault(id, field, part) != "" || target.Outputs.listFault(r) != "" {
			out = append(out, r)
		}
	}
	return out
}

// callCycle reports whether the jobs that target calls lead back to the job
// name. It gives the loop of names from name back to name.
func callCycle(sj StepJobs, name string, target *Job) ([]string, bool) {
	seen := map[string]bool{}
	var loop []string
	var walk func(cur *Job, depth int) bool
	walk = func(cur *Job, depth int) bool {
		seen[cur.Name] = true
		for _, s := range cur.Steps {
			if s.Type() != StepJob {
				continue
			}
			next, ok := sj.StepJob(ResolveStepRef(cur.Name, s.Job))
			if !ok {
				continue
			}
			if next.Name == name {
				loop = []string{cur.Name, name}
				return true
			}
			if !seen[next.Name] && depth < maxCallDepth && walk(next, depth+1) {
				loop = append([]string{cur.Name}, loop...)
				return true
			}
		}
		return false
	}
	if !walk(target, 1) {
		return nil, false
	}
	return append([]string{name}, loop...), true
}

// calledJobs lists the jobs that the Job steps of j call. A step whose job is
// not in the workspace gives none.
func (j *Job) calledJobs(sj StepJobs) []*Job {
	var out []*Job
	for _, s := range j.Steps {
		if s.Type() == StepJob {
			if target, ok := sj.StepJob(ResolveStepRef(j.Name, s.Job)); ok {
				out = append(out, target)
			}
		}
	}
	return out
}

// calledOutputIssues lists the job outputs that only a Job step could give
// and that no called job declares.
func (j *Job) calledOutputIssues(called []*Job) IssueList {
	if !j.IsSteps() {
		return nil
	}
	var out IssueList
	for _, o := range j.Outputs {
		if j.stepGives(o.Name, false) || slices.ContainsFunc(called, func(t *Job) bool {
			_, ok := t.Outputs.Get(o.Name)
			return ok
		}) {
			continue
		}
		out = append(out, Issue{Path: "outputs." + o.Name, Code: CodeOutputSource, Severity: SeverityError, Message: "no step gives this output"})
	}
	return out
}
