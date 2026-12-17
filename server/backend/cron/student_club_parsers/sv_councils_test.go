package student_club_parsers

import (
	_ "embed"
	"strings"
	"testing"

	"github.com/guregu/null"
	"github.com/stretchr/testify/require"
)

//go:embed sv_studentcouncils_en_12-26.html
var htmlStudentCouncilsEn string

//go:embed sv_studentcouncils_de_12-26.html
var htmlStudentCouncilsDe string

func TestParseStudentCouncils(t *testing.T) {
	expectedCollections := []SVStudentCouncilCollection{
		{Name: "TUM School of Computation, Information and Technology (CIT)"},
		{Name: "TUM School of Engineering and Design (TUM ED)"},
		{Name: "TUM School of Natural Sciences"},
		{Name: "TUM School of Life Sciences (LS)"},
		{Name: "TUM School of Medicine and Health"},
		{Name: "TUM School of Management"},
		{Name: "TUM School of Social Sciences and Technology (SOT)"},
		{Name: "TUM Campus Straubing (CS)"},
	}
	for _, tc := range []struct {
		name         string
		html         string
		councilCount int
	}{
		{name: "english", html: htmlStudentCouncilsEn, councilCount: 22},
		{name: "german", html: htmlStudentCouncilsDe, councilCount: 23},
	} {
		t.Run(tc.name, func(t *testing.T) {
			councils, collections, err := ParseStudentCouncils(strings.NewReader(tc.html))
			require.NoError(t, err)
			require.Equal(t, expectedCollections, collections)
			require.Len(t, councils, tc.councilCount)

			require.Equal(t, SVStudentCouncil{
				Name:       "Elektrotechnik und Informationstechnik (EI)",
				Collection: "TUM School of Computation, Information and Technology (CIT)",
				ImageUrl:   null.StringFrom("https://www.sv.tum.de/fileadmin/w00bdj/www/Logos/FS-Logos_Neu/fachschaft-ei-400-240.svg"),
				LinkUrl:    null.StringFrom("https://www.fs.ei.tum.de/"),
			}, councils[0])

			byName := make(map[string][]SVStudentCouncil)
			for _, council := range councils {
				require.NotEmpty(t, council.Name)
				require.True(t, council.LinkUrl.Valid, council.Name)
				require.True(t, council.ImageUrl.Valid, council.Name)
				require.True(t, strings.HasPrefix(council.ImageUrl.String, "https://www.sv.tum.de/fileadmin/"), council.ImageUrl.String)
				byName[council.Name] = append(byName[council.Name], council)
			}

			// entities are decoded, not re-escaped
			require.Contains(t, byName, "Forstwissenschaft & Ressourcenmanagement (Forst)")
			// the link to the council, not the "back to top" anchor
			require.Equal(t, null.StringFrom("https://www.cs.tum.de/studium/fachschaft/"), byName["TUM Campus Straubing (CS)"][0].LinkUrl)
			// councils responsible for several schools are listed under each of them
			mpic := byName["Mathematik/Physik/Informatik/Chemie (MPIC)"]
			require.Len(t, mpic, 2)
			require.Equal(t, "TUM School of Computation, Information and Technology (CIT)", mpic[0].Collection)
			require.Equal(t, "TUM School of Natural Sciences", mpic[1].Collection)
		})
	}

	t.Run("subtitle becomes the description", func(t *testing.T) {
		councils, _, err := ParseStudentCouncils(strings.NewReader(htmlStudentCouncilsDe))
		require.NoError(t, err)
		var scw *SVStudentCouncil
		for i := range councils {
			if councils[i].Name == "Student Council Weihenstephan (SCW)" {
				scw = &councils[i]
			}
		}
		require.NotNil(t, scw)
		require.Equal(t, "TUM School of Life Sciences (LS)", scw.Collection)
		require.Equal(t, null.StringFrom("Ehem. Rat der Studentischen Vertretungen Weihenstephan"), scw.Description)
		require.Equal(t, null.StringFrom("https://www.sv.tum.de/rstv/startseite/"), scw.LinkUrl)
	})

	t.Run("layout change is an error", func(t *testing.T) {
		_, _, err := ParseStudentCouncils(strings.NewReader(`<html><body><div class="frame frame-type-header"><h2>School</h2></div></body></html>`))
		require.Error(t, err)
		_, _, err = ParseStudentCouncils(strings.NewReader(`<html><body><div class="frame c-card"><figure><a href="https://example.com"><img src="/a.svg"></a><figcaption>X</figcaption></figure></div></body></html>`))
		require.Error(t, err)
	})
}
