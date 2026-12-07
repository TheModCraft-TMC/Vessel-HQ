package updatehistory

import (
	"context"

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
	trigger  portainer.ImageUpdateTrigger
	actor    Actor
	repull   bool
}

// Deploy records a pending entry per workload, deploys, then records the outcome.
func (d recordedDeployment) Deploy(ctx context.Context) error {
	run := d.recorder.Begin(ctx, d.endpoint, d.stack, d.trigger, d.actor, d.repull)
	err := d.Deployment.Deploy(ctx)
	run.Finish(ctx, err)

	return err
}

// Deployment wraps a stack deployment so that running it records image update history.
// The stack is read when the deployment starts, not when it is wrapped.
func (r *Recorder) Deployment(inner Deployment, endpoint *portainer.Endpoint, stack *portainer.Stack, trigger portainer.ImageUpdateTrigger, actor Actor, repull bool) Deployment {
	if r == nil || inner == nil || stack == nil ||
		(stack.Type != portainer.DockerComposeStack && stack.Type != portainer.DockerSwarmStack) {
		return inner
	}

	return recordedDeployment{Deployment: inner, recorder: r, endpoint: endpoint, stack: stack, trigger: trigger, actor: actor, repull: repull}
}
