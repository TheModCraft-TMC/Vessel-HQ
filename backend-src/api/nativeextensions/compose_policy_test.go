package nativeextensions

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func composeRecord(requested, granted []Permission) Record {
	return Record{ID: 3, Revision: 1, Status: "approved", TrustedNativeUI: true, Grants: granted, Manifest: Manifest{ID: "org.example.release", Name: "Release", Version: "1", APIVersion: "v1", PackageDigest: "sha256:" + strings.Repeat("c", 64), Permissions: requested}}
}

func TestComposePermissionValidation(t *testing.T) {
	valid := [][]Permission{
		{{Capability: ComposeDeployCapability, EnvironmentIDs: []int{1}}},
		{{Capability: ComposeDeployCapability, EnvironmentIDs: []int{1}, LabelPrefixes: []string{"example."}, PublishPorts: true}},
		{{Capability: LabelsReadCapability, EnvironmentIDs: []int{1}, OwnedStacks: true, LabelPrefixes: []string{"example."}}},
		{{Capability: "stacks.images.read", EnvironmentIDs: []int{1}, OwnedStacks: true}},
	}
	for _, ps := range valid {
		require.NoError(t, validatePermissions(ps), "%+v", ps)
	}
	invalid := [][]Permission{
		{{Capability: ComposeDeployCapability}},
		{{Capability: ComposeDeployCapability, EnvironmentIDs: []int{1}, StackIDs: []int{2}}},
		{{Capability: ComposeDeployCapability, EnvironmentIDs: []int{1}, LabelPrefixes: []string{"traefik."}}},
		{{Capability: ComposeDeployCapability, EnvironmentIDs: []int{1}, LabelPrefixes: []string{"com."}}},
		{{Capability: LabelsReadCapability, EnvironmentIDs: []int{1}, OwnedStacks: true}},
		{{Capability: LabelsReadCapability, EnvironmentIDs: []int{1}, LabelPrefixes: []string{"example."}}},
		{{Capability: "stacks.gitops.sync", EnvironmentIDs: []int{1}, OwnedStacks: true}},
		// Topology reads go through the gRPC gateway, which only knows explicit stack scopes.
		{{Capability: "stacks.network.read", EnvironmentIDs: []int{1}, OwnedStacks: true}},
		{{Capability: "stacks.images.read", EnvironmentIDs: []int{1}, StackIDs: []int{2}, PublishPorts: true}},
		{{Capability: "stacks.images.read", EnvironmentIDs: []int{1}, StackIDs: []int{2}, LabelPrefixes: []string{"example."}}},
	}
	for _, ps := range invalid {
		require.Error(t, validatePermissions(ps), "%+v", ps)
	}
}

func TestComposeApprovalIsASubsetOfTheRequest(t *testing.T) {
	requested := []Permission{{Capability: "ui.native"}, {Capability: ComposeDeployCapability, EnvironmentIDs: []int{1}, LabelPrefixes: []string{"example."}}, {Capability: "stacks.images.read", EnvironmentIDs: []int{1}, StackIDs: []int{5}}}
	record := composeRecord(requested, nil)
	approve := func(grants ...Permission) error {
		a := Approval{Revision: 1, TrustedNativeUI: true, Grants: append([]Permission{{Capability: "ui.native"}}, grants...)}
		return a.ValidateFor(record)
	}
	require.NoError(t, approve(Permission{Capability: ComposeDeployCapability, EnvironmentIDs: []int{1}}))
	require.NoError(t, approve(Permission{Capability: ComposeDeployCapability, EnvironmentIDs: []int{1}, LabelPrefixes: []string{"example."}}))
	require.ErrorIs(t, approve(Permission{Capability: ComposeDeployCapability, EnvironmentIDs: []int{1}, PublishPorts: true}), ErrDenied)
	require.ErrorIs(t, approve(Permission{Capability: ComposeDeployCapability, EnvironmentIDs: []int{1}, LabelPrefixes: []string{"other.ns."}}), ErrDenied)
	require.ErrorIs(t, approve(Permission{Capability: "stacks.images.read", EnvironmentIDs: []int{1}, OwnedStacks: true}), ErrDenied)
}

func TestOwnedStackAuthorization(t *testing.T) {
	owned := Permission{Capability: "stacks.images.read", EnvironmentIDs: []int{1}, OwnedStacks: true}
	record := composeRecord([]Permission{owned}, []Permission{owned})
	require.NoError(t, AuthorizeOwnedStack(record, "stacks.images.read", 1, true))
	require.ErrorIs(t, AuthorizeOwnedStack(record, "stacks.images.read", 1, false), ErrDenied)
	require.ErrorIs(t, AuthorizeOwnedStack(record, "stacks.images.read", 2, true), ErrDenied)
	require.ErrorIs(t, AuthorizeOwnedStack(record, "stacks.images.update", 1, true), ErrDenied)
	require.ErrorIs(t, AuthorizeStackCapability(record, "stacks.images.read", 1, 9), ErrDenied, "owned grants never cover explicit stack checks")
	explicitOnly := composeRecord([]Permission{{Capability: "stacks.images.read", EnvironmentIDs: []int{1}, StackIDs: []int{2}}}, []Permission{{Capability: "stacks.images.read", EnvironmentIDs: []int{1}, StackIDs: []int{2}}})
	require.ErrorIs(t, AuthorizeOwnedStack(explicitOnly, "stacks.images.read", 1, true), ErrDenied)
}
