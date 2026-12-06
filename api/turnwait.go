package api

import (
	"errors"

	"github.com/staysup/agentbus/queue"
)

// TurnWait is an observed reason a queued turn cannot start. It is a read of
// the existing copy and machine records, not another scheduling decision.
type TurnWait struct {
	Reason  string `json:"reason" doc:"copy_machine_offline: the machine holding this workspace's open copy has not been seen by control in the last minute. This is one observed obstacle, not every possible reason a turn waits."`
	Machine string `json:"machine" doc:"The machine holding the copy, as GET /api/v0/runners names it. Another idle machine cannot take this turn."`
	Runner  string `json:"runner" doc:"The runner recorded as holding the copy. A fresh runner reporting the same machine clears this offline reason."`
	Name    string `json:"name" doc:"The recorded runner's name, or the machine id when it has no name."`
}

// waitingFor uses the same machine-presence rule as folder operations. A stale
// CLI report alone does not mean the machine is offline, and a new sign-in on
// the same machine must not leave the old runner's offline warning behind.
func (a *API) waitingFor(j queue.Job) (*TurnWait, error) {
	if a.cfg.Queue == nil || j.Kind != queue.KindTurn || j.State != queue.Queued || j.Ended != nil || j.CancelRequested || started(j) {
		return nil, nil
	}
	// List rows omit the copy and attempts. Read the full job so the copy's
	// latest close/put-away and a turn that started meanwhile both count.
	current, err := a.cfg.Queue.Get(j.Team, j.ID)
	if err != nil {
		return nil, err
	}
	cp := current.Workspace
	if current.State != queue.Queued || current.Ended != nil || current.CancelRequested || started(current) ||
		cp == nil || cp.Runner == "" || cp.CopyClosed || cp.Closed != nil || cp.Removed != nil ||
		(cp.Kind != queue.WorkspaceCopy && cp.Kind != queue.WorkspaceWorktree) {
		return nil, nil
	}
	owner, err := a.cfg.Queue.GetRunner(j.Team, cp.Runner)
	if errors.Is(err, queue.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if owner.Caps == nil || owner.Caps.Role != "" || owner.Caps.MachineID() == "" {
		return nil, nil
	}
	// A legacy copy can live on a different machine from its source folder.
	// Its recorded owner, not spec.machine (the folder), holds the copy.
	machine := owner.Caps.MachineID()
	online, err := a.cfg.Queue.MachineSeen(j.Team, machine)
	if err != nil || online {
		return nil, err
	}
	return &TurnWait{Reason: "copy_machine_offline", Machine: machine, Runner: cp.Runner,
		Name: firstNonEmpty(owner.Name, machine)}, nil
}

func (a *API) waitingView(j queue.Job) (Turn, error) {
	v := a.waiting(j)
	var err error
	v.WaitingFor, err = a.waitingFor(j)
	return v, err
}
