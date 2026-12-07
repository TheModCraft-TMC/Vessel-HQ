package updatehistory

import (
	"context"
	"time"

	portainer "github.com/portainer/portainer/api"
)

// Deployment matches deployments.StackDeploymentConfiger without importing it.
type Deployment interface {
	Deploy(ctx context.Context) error
	Undeploy(ctx context.Context) error
	GetResponse() string
}

type recordedDeployment struct {
	Deployment
	recorder *Recorder
	endpoint *portainer.Endpoint
	stack    *portainer.Stack
	opts     Options

	// before is what ran before a recovery teardown removed it
	before []Workload
}

// Undeploy captures what the stack runs before a retry tears down the errored
// stack, so the update still knows the digests it replaces.
func (d *recordedDeployment) Undeploy(ctx context.Context) error {
	if before, ok := d.recorder.workloads(ctx, d.endpoint, d.stack); ok && before != nil {
		d.before = before
	}

	return d.Deployment.Undeploy(ctx)
}

// Deploy records a pending entry per workload, deploys, then records the outcome.
// The deployment gets the full time its context had when Deploy was called,
// however long recording waited for the stack.
func (d *recordedDeployment) Deploy(ctx context.Context) error {
	deadline, bounded := ctx.Deadline()
	budget := time.Until(deadline)

	run := d.recorder.begin(ctx, d.endpoint, d.stack, d.opts, d.before)
	defer run.Release(ctx)

	if bounded {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.WithoutCancel(ctx), budget)
		defer cancel()
	}

	err := d.Deployment.Deploy(ctx)
	run.Finish(ctx, err)

	return err
}

// Deployment wraps a stack deployment so that running it records image update history.
// The stack is read when the deployment starts, not when it is wrapped.
func (r *Recorder) Deployment(inner Deployment, endpoint *portainer.Endpoint, stack *portainer.Stack, opts Options) Deployment {
	if r == nil || inner == nil || stack == nil ||
		(stack.Type != portainer.DockerComposeStack && stack.Type != portainer.DockerSwarmStack) {
		return inner
	}

	return &recordedDeployment{Deployment: inner, recorder: r, endpoint: endpoint, stack: stack, opts: opts}
}
