package workflows

import (
	"strings"
	"testing"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/dataservices"
	"github.com/portainer/portainer/api/datastore"
	gittypes "github.com/portainer/portainer/api/git/types"
	ce "github.com/portainer/portainer/api/gitops/workflows"
	"github.com/portainer/portainer/api/stacks/stackutils"
	"github.com/segmentio/encoding/json"

	"github.com/stretchr/testify/require"
)

func TestFetchWorkflowByID_RedactsWebhookForUsersWhoCannotManageTheStack(t *testing.T) {
	t.Parallel()

	const webhook = "05de31a2-79fa-4644-9c12-faa67e5c49f0"

	for _, tc := range []struct {
		name                 string
		accessLevel          portainer.ResourceAccessLevel
		allowStackManagement bool
		expectWebhook        bool
	}{
		{name: "read-write access with stack management", accessLevel: portainer.ReadWriteAccessLevel, allowStackManagement: true, expectWebhook: true},
		{name: "read-only access", accessLevel: portainer.ReadOnlyAccessLevel, allowStackManagement: true, expectWebhook: false},
		{name: "read-write access without stack management", accessLevel: portainer.ReadWriteAccessLevel, allowStackManagement: false, expectWebhook: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, store := datastore.MustNewTestStore(t, false, true)

			var wfID portainer.WorkflowID
			require.NoError(t, store.UpdateTx(func(tx dataservices.DataStoreTx) error {
				group := &portainer.EndpointGroup{Name: "Unassigned"}
				require.NoError(t, tx.EndpointGroup().Create(group))
				require.NoError(t, tx.Endpoint().Create(&portainer.Endpoint{
					ID:                 1,
					Name:               "docker",
					Type:               portainer.DockerEnvironment,
					GroupID:            group.ID,
					UserAccessPolicies: portainer.UserAccessPolicies{2: {}},
					SecuritySettings:   portainer.EndpointSecuritySettings{AllowStackManagementForRegularUsers: tc.allowStackManagement},
				}))

				stack := &portainer.Stack{
					ID: 1, Name: "webhooked", EndpointID: 1, Type: portainer.DockerComposeStack,
					AutoUpdate: &portainer.AutoUpdateSettings{Webhook: webhook},
					GitConfig:  &gittypes.RepoConfig{URL: "https://github.com/x/repo", ConfigFilePath: "docker-compose.yml"},
				}
				mustCreateGitWorkflow(t, tx, stack)
				wfID = stack.WorkflowID

				return tx.ResourceControl().Create(&portainer.ResourceControl{
					ResourceID:   stackutils.ResourceControlID(1, "webhooked"),
					Type:         portainer.StackResourceControl,
					UserAccesses: []portainer.UserResourceAccess{{UserID: 2, AccessLevel: tc.accessLevel}},
				})
			}))

			var detail *ce.Workflow
			require.NoError(t, store.ViewTx(func(tx dataservices.DataStoreTx) error {
				var err error
				detail, err = fetchWorkflowByID(tx, nil, nonAdminContext(), wfID)
				return err
			}))

			body, err := json.Marshal(detail)
			require.NoError(t, err)
			require.Equal(t, tc.expectWebhook, strings.Contains(string(body), webhook), string(body))

			stored, err := store.Stack().Read(1)
			require.NoError(t, err)
			require.Equal(t, webhook, stored.AutoUpdate.Webhook, "the stored stack must keep its webhook")
		})
	}
}
