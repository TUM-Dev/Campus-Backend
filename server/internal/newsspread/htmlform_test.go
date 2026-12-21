package newsspread

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestParseFormAndMutators(t *testing.T) {
	raw := `<!-- <form id="Ignored"></form> -->
	<form id="NewsitemAddForm" method="post" action="/newsitems/add">
		<input type="hidden" name="_method" value="POST">
		<input type="hidden" name="data[Newsitem][mo]" value="0">
		<input type="checkbox" name="data[Newsitem][mo]" value="on" checked>
		<input type="checkbox" name="data[Newsitem][di]" value="on">
		<input type="text" name="disabled_field" value="skip" disabled>
		<select name="data[Newsitem][template_id]">
			<option value="1276">Text</option>
			<option value="1278" selected>Large</option>
		</select>
		<select name="default_first">
			<option value="a">A</option>
			<option value="b">B</option>
		</select>
		<textarea name="notes">Hello &amp; world</textarea>
		<input type="password" name="data[User][pw]">
	</form>`

	fd, err := ParseForm(raw, "NewsitemAddForm")
	require.NoError(t, err)
	require.Equal(t, "/newsitems/add", fd.Action)
	require.Equal(t, "POST", fd.Method)

	val, ok := fd.Get("data[Newsitem][mo]")
	require.True(t, ok)
	require.Equal(t, "on", val)
	_, ok = fd.Get("data[Newsitem][di]")
	require.False(t, ok)
	_, ok = fd.Get("disabled_field")
	require.False(t, ok)
	val, _ = fd.Get("data[Newsitem][template_id]")
	require.Equal(t, "1278", val)
	val, _ = fd.Get("default_first")
	require.Equal(t, "a", val)
	val, _ = fd.Get("notes")
	require.Equal(t, "Hello & world", val)

	require.Equal(t, "data[User][pw]", FindPasswordInputName(raw))

	fd.Set("data[Newsitem][template_id]", "1276")
	val, _ = fd.Get("data[Newsitem][template_id]")
	require.Equal(t, "1276", val)

	fd.ReplaceAll("tag", "one", "two")
	fd.Delete("notes")
	_, ok = fd.Get("notes")
	require.False(t, ok)
	encoded := fd.Encode()
	require.Contains(t, encoded, "data%5BNewsitem%5D%5Bmo%5D=0&data%5BNewsitem%5D%5Bmo%5D=on")
	require.Contains(t, encoded, "tag=one&tag=two")
}
