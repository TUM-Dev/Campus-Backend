package api_test

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSwaggerLanguagePreferences(t *testing.T) {
	data, err := os.ReadFile("campus_backend.swagger.json")
	require.NoError(t, err)
	var spec struct {
		BasePath string
		Paths    map[string]struct {
			Get struct {
				Parameters []struct {
					Name, In string
					Required bool
					Enum     []string
					Default  json.RawMessage
				}
			}
		}
	}
	require.NoError(t, json.Unmarshal(data, &spec))
	require.Equal(t, "/v1", spec.BasePath)
	for _, path := range []string{"/news", "/news/sources", "/events", "/events/sources", "/student_clubs", "/student_groups"} {
		t.Run(path, func(t *testing.T) {
			for _, param := range spec.Paths[path].Get.Parameters {
				if param.Name != "language" || param.In != "query" {
					continue
				}
				require.False(t, param.Required)
				require.ElementsMatch(t, []string{"German", "English"}, param.Enum)
				if path == "/student_clubs" || path == "/student_groups" {
					require.JSONEq(t, `"German"`, string(param.Default))
				} else {
					require.Nil(t, param.Default, "omitting language must keep all feed editions")
				}
				return
			}
			t.Fatal("missing language query parameter")
		})
	}
}
