package model

import (
	"testing"

	"github.com/guregu/null"
	"github.com/stretchr/testify/require"
)

func TestNormalizeDirectoryURL(t *testing.T) {
	t.Parallel()
	cases := []struct {
		raw  string
		want string
	}{
		{"", ""},
		{"   ", ""},
		{"https://TUM.Dev/", "https://tum.dev"},
		{"HTTP://Example.COM/club///#about", "http://example.com/club"},
		{"https://example.org/path/?a=1#frag", "https://example.org/path?a=1"},
		{"example.org/no-scheme/", "example.org/no-scheme"},
	}
	for _, tc := range cases {
		require.Equal(t, tc.want, NormalizeDirectoryURL(tc.raw), "raw=%q", tc.raw)
	}
}

func TestNormalizeDirectoryName(t *testing.T) {
	t.Parallel()
	cases := []struct {
		raw  string
		want string
	}{
		{"", ""},
		{"  TUM\u00a0Robotics\u00ad  Club \n ", "tum robotics club"},
		{"AG\u00adJLC", "agjlc"},
		{"EESTEC  LC\tMunich", "eestec lc munich"},
	}
	for _, tc := range cases {
		require.Equal(t, tc.want, NormalizeDirectoryName(tc.raw), "raw=%q", tc.raw)
	}
}

func TestDirectoryTargetForEntry(t *testing.T) {
	t.Parallel()
	mt, mk := DirectoryTargetForEntry("TUM Dev", null.StringFrom("https://TUM.Dev/"))
	require.Equal(t, DirectoryMatchURL, mt)
	require.Equal(t, "https://tum.dev", mk)

	mt, mk = DirectoryTargetForEntry("TUM\u00a0Robotics", null.String{})
	require.Equal(t, DirectoryMatchName, mt)
	require.Equal(t, "tum robotics", mk)

	mt, mk = DirectoryTargetForEntry("TUM Robotics", null.StringFrom("   "))
	require.Equal(t, DirectoryMatchName, mt)
	require.Equal(t, "tum robotics", mk)
}

func TestDirectoryLinkIndex(t *testing.T) {
	t.Parallel()
	links := []ClubDirectoryLink{
		{ID: 1, ClubID: 10, DirectoryKind: DirectoryKindClub, MatchType: DirectoryMatchURL, MatchKey: "https://tum.dev"},
		{ID: 2, ClubID: 20, DirectoryKind: DirectoryKindClub, MatchType: DirectoryMatchName, MatchKey: "tum robotics"},
		{ID: 3, ClubID: 30, DirectoryKind: DirectoryKindCouncil, MatchType: DirectoryMatchURL, MatchKey: "https://tum.dev"},
	}
	idx := NewDirectoryLinkIndex(links)

	// URL match works regardless of casing/trailing slash/fragment and isolates club vs council.
	id, ok := idx.ClubID(DirectoryKindClub, "Different Name", null.StringFrom("HTTPS://tum.dev/#top"))
	require.True(t, ok)
	require.Equal(t, uint64(10), id)

	id, ok = idx.ClubID(DirectoryKindCouncil, "Different Name", null.StringFrom("https://tum.dev/"))
	require.True(t, ok)
	require.Equal(t, uint64(30), id)

	// URL takes precedence over name.
	id, ok = idx.ClubID(DirectoryKindClub, "TUM Robotics", null.StringFrom("https://tum.dev/"))
	require.True(t, ok)
	require.Equal(t, uint64(10), id)

	// Name fallback still matches when a URL is later added.
	id, ok = idx.ClubID(DirectoryKindClub, "TUM\u00a0Robotics\u00ad", null.StringFrom("https://robotics.example/"))
	require.True(t, ok)
	require.Equal(t, uint64(20), id)

	// Unmatched council with same name does not cross-match club.
	_, ok = idx.ClubID(DirectoryKindCouncil, "TUM Robotics", null.String{})
	require.False(t, ok)

	// Nil index safely misses.
	var nilIdx *DirectoryLinkIndex
	_, ok = nilIdx.ClubID(DirectoryKindClub, "TUM Robotics", null.String{})
	require.False(t, ok)
}
