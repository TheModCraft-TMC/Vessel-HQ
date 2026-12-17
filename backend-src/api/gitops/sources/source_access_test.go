package sources

import (
	"net/http"
	"strconv"
	"strings"
	"testing"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/dataservices/source"
	"github.com/portainer/portainer/api/datastore"
	gittypes "github.com/portainer/portainer/api/git/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestValidateSourceForStack_ValidGitSource_ReturnsNoError(t *testing.T) {
	t.Parallel()
	_, store := datastore.MustNewTestStore(t, false, false)

	src := &portainer.Source{
		Type: portainer.SourceTypeGit,
		Git:  &gittypes.GitSource{URL: "https://github.com/org/repo"},
	}
	require.NoError(t, store.Source().Create(adminUserContext, src))

	_, httpErr := ValidateGitSourceAccess(store, adminUserContext, src.ID)
	assert.Nil(t, httpErr)
}

func TestValidateSourceForStack_SourceNotFound_Returns404(t *testing.T) {
	t.Parallel()
	_, store := datastore.MustNewTestStore(t, false, false)

	_, httpErr := ValidateGitSourceAccess(store, adminUserContext, portainer.SourceID(999))
	require.NotNil(t, httpErr)
	assert.Equal(t, http.StatusNotFound, httpErr.StatusCode)
}

func TestValidateSecretMappingsAccess(t *testing.T) {
	t.Parallel()
	_, store := datastore.MustNewTestStore(t, false, false)

	newVault := func(src portainer.Source) portainer.SourceID {
		src.Type = portainer.SourceTypeVault
		src.Vault = &portainer.VaultConfig{Address: "https://vault.example.test", KVVersion: 2}
		require.NoError(t, store.Source().Create(adminUserContext, &src))
		return src.ID
	}

	private := newVault(portainer.Source{Name: "private"})
	adminOnly := newVault(portainer.Source{Name: "admin-only", AdministratorsOnly: true})
	sharedWithUser := newVault(portainer.Source{Name: "user", UserAccesses: []portainer.UserID{2}})
	sharedWithTeam := newVault(portainer.Source{Name: "team", TeamAccesses: []portainer.TeamID{7}})
	public := newVault(portainer.Source{Name: "public", Public: true})

	gitSrc := &portainer.Source{Type: portainer.SourceTypeGit, Public: true, Git: &gittypes.GitSource{URL: "https://example.test/repo.git"}}
	require.NoError(t, store.Source().Create(adminUserContext, gitSrc))

	user := source.NewUserContext(&portainer.User{ID: 2, Role: portainer.StandardUserRole}, nil)
	teamMember := source.NewUserContext(&portainer.User{ID: 3, Role: portainer.StandardUserRole}, []portainer.TeamMembership{{UserID: 3, TeamID: 7}})

	mapping := func(id portainer.SourceID) portainer.StackSecretMapping {
		return portainer.StackSecretMapping{Name: "TOKEN", SourceID: id, Path: "kv/app", Key: "token"}
	}

	tests := []struct {
		name     string
		user     source.UserContext
		mappings []portainer.StackSecretMapping
		stored   []portainer.StackSecretMapping
		status   int
	}{
		{name: "no mappings", user: user},
		{name: "admin can map any Vault source", user: adminUserContext, mappings: []portainer.StackSecretMapping{mapping(private), mapping(adminOnly)}},
		{name: "user with direct access", user: user, mappings: []portainer.StackSecretMapping{mapping(sharedWithUser)}},
		{name: "team member with team access", user: teamMember, mappings: []portainer.StackSecretMapping{mapping(sharedWithTeam)}},
		{name: "public source", user: user, mappings: []portainer.StackSecretMapping{mapping(public)}},
		{name: "user without access is refused", user: user, mappings: []portainer.StackSecretMapping{mapping(private)}, status: http.StatusForbidden},
		{name: "one refused mapping refuses the request", user: user, mappings: []portainer.StackSecretMapping{mapping(public), mapping(private)}, status: http.StatusForbidden},
		{name: "admin-only source is refused for a user", user: user, mappings: []portainer.StackSecretMapping{mapping(adminOnly)}, status: http.StatusForbidden},
		{name: "team access does not cover other users", user: user, mappings: []portainer.StackSecretMapping{mapping(sharedWithTeam)}, status: http.StatusForbidden},
		{name: "missing source looks like a refused one", user: user, mappings: []portainer.StackSecretMapping{mapping(999)}, status: http.StatusForbidden},
		{name: "git source is not a secret source", user: adminUserContext, mappings: []portainer.StackSecretMapping{mapping(gitSrc.ID)}, status: http.StatusBadRequest},
		{name: "stored mapping is kept", user: user, mappings: []portainer.StackSecretMapping{mapping(private)}, stored: []portainer.StackSecretMapping{mapping(private)}},
		{
			name:     "renamed stored mapping is kept",
			user:     user,
			mappings: []portainer.StackSecretMapping{{Name: "OTHER", SourceID: private, Path: "kv/app", Key: "token"}},
			stored:   []portainer.StackSecretMapping{mapping(private)},
		},
		{
			name:     "other path on a stored source is refused",
			user:     user,
			mappings: []portainer.StackSecretMapping{{Name: "TOKEN", SourceID: private, Path: "kv/other", Key: "token"}},
			stored:   []portainer.StackSecretMapping{mapping(private)},
			status:   http.StatusForbidden,
		},
		{
			name:     "other key on a stored path is refused",
			user:     user,
			mappings: []portainer.StackSecretMapping{{Name: "TOKEN", SourceID: private, Path: "kv/app"}},
			stored:   []portainer.StackSecretMapping{mapping(private)},
			status:   http.StatusForbidden,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			httpErr := ValidateSecretMappingsAccess(store, tc.user, tc.mappings, tc.stored)
			if tc.status == 0 {
				assert.Nil(t, httpErr)
				return
			}

			require.NotNil(t, httpErr)
			assert.Equal(t, tc.status, httpErr.StatusCode)
		})
	}

	// A refused and a missing source give the same message
	refused := ValidateSecretMappingsAccess(store, user, []portainer.StackSecretMapping{{SourceID: private}}, nil)
	missing := ValidateSecretMappingsAccess(store, user, []portainer.StackSecretMapping{{SourceID: private + 1000}}, nil)
	require.NotNil(t, refused)
	require.NotNil(t, missing)
	assert.Equal(t, strings.ReplaceAll(refused.Message, strconv.Itoa(int(private)), "N"), strings.ReplaceAll(missing.Message, strconv.Itoa(int(private+1000)), "N"))
}
