package workflows

import (
	"testing"

	portainer "github.com/portainer/portainer/api"

	"github.com/stretchr/testify/require"
)

func TestDeriveStackWorkflowFields_HidesWebhookFromReadOnlyStacks(t *testing.T) {
	t.Parallel()

	stack := portainer.Stack{AutoUpdate: &portainer.AutoUpdateSettings{Webhook: "secret-webhook", Interval: "5m"}}

	fields := DeriveStackWorkflowFields(stack, WorkflowPhaseStatus{}, WorkflowPhaseStatus{})
	require.Equal(t, "secret-webhook", fields.AutoUpdate.Webhook)

	stack.ReadOnly = true
	fields = DeriveStackWorkflowFields(stack, WorkflowPhaseStatus{}, WorkflowPhaseStatus{})
	require.Empty(t, fields.AutoUpdate.Webhook)
	require.Equal(t, "5m", fields.AutoUpdate.Interval)
	require.Equal(t, "secret-webhook", stack.AutoUpdate.Webhook, "the stored stack must not change")
}
