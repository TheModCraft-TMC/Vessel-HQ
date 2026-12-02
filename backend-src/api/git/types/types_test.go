package gittypes

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestNormalizeURL(t *testing.T) {
	t.Parallel()

	f := func(input, expected string) {
		t.Helper()
		got, err := NormalizeURL(input)
		require.NoError(t, err)
		require.Equal(t, expected, got)
	}

	f("https://github.com/org/repo.git", "https://github.com/org/repo")
	f("https://github.com/org/repo/", "https://github.com/org/repo")
	f("https://github.com/org/repo.git/", "https://github.com/org/repo")
	f("HTTPS://github.com/org/repo", "https://github.com/org/repo")
	f("https://GitHub.COM/org/repo", "https://github.com/org/repo")
	f("https://user:pass@github.com/org/repo.git", "https://github.com/org/repo")
	f("https://github.com/org/repo", "https://github.com/org/repo")
}

func TestSameRepository(t *testing.T) {
	t.Parallel()

	require.True(t, SameRepository("https://Example.com/org/repo", "https://example.com/org/repo.git/"))
	require.True(t, SameRepository("https://example.com/org/repo", "https://user:pass@example.com/org/repo"))
	require.False(t, SameRepository("https://example.com/org/repo", "https://example.com/org/other"))
	require.False(t, SameRepository("https://example.com/org/repo", "http://example.com/org/repo"))
	require.False(t, SameRepository("https://example.com/org/repo", "://bad"))
}

func TestCredentialsReusable(t *testing.T) {
	t.Parallel()

	const stored = "https://example.com/org/repo"

	require.True(t, CredentialsReusable(stored, false, stored, false))
	require.True(t, CredentialsReusable(stored, true, stored, true))
	require.True(t, CredentialsReusable(stored, true, stored, false))
	require.False(t, CredentialsReusable(stored, false, stored, true))
	require.False(t, CredentialsReusable(stored, false, stored+"/", false))
	require.False(t, CredentialsReusable(stored, false, "https://other.example.com/org/repo", false))
}
