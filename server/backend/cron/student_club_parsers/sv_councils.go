package student_club_parsers

import (
	"errors"
	"io"
	"net/url"
	"strings"

	"github.com/PuerkitoBio/goquery"
	"github.com/guregu/null"
	log "github.com/sirupsen/logrus"
)

// svBaseUrl resolves the relative image and link paths on sv.tum.de
var svBaseUrl = &url.URL{Scheme: "https", Host: "www.sv.tum.de", Path: "/"}

type SVStudentCouncil struct {
	Name        string
	Collection  string
	Description null.String
	ImageUrl    null.String
	LinkUrl     null.String
}

type SVStudentCouncilCollection struct {
	Name string
}

// ParseStudentCouncils parses the student council ("Fachschaften") page of sv.tum.de.
//
// The page consists of header frames (<h2> with the school name) followed by card frames
// (div.frame.c-card), each holding a linked logo with the council's name as <figcaption>.
// A council may be listed under several schools.
func ParseStudentCouncils(reader io.Reader) ([]SVStudentCouncil, []SVStudentCouncilCollection, error) {
	doc, err := goquery.NewDocumentFromReader(reader)
	if err != nil {
		log.WithError(err).Error("Error while parsing student councils into goquery document")
		return nil, nil, err
	}
	councils := make([]SVStudentCouncil, 0)
	collections := make([]SVStudentCouncilCollection, 0)
	councilsPerCollection := make(map[string]int)
	currentCollection := ""
	var parseErr error
	doc.Find("div.frame").EachWithBreak(func(_ int, s *goquery.Selection) bool {
		switch {
		case s.HasClass("frame-type-header") && s.Find("h2").Length() > 0:
			name := trimSpaces(s.Find("h2").First().Text())
			if name == "" {
				return true
			}
			if _, seen := councilsPerCollection[name]; !seen {
				collections = append(collections, SVStudentCouncilCollection{Name: name})
				councilsPerCollection[name] = 0
			}
			currentCollection = name
		case s.HasClass("c-card"):
			if currentCollection == "" {
				parseErr = errors.New("found a student council card before any section header")
				return false
			}
			council, ok := parseCouncilCard(s)
			if !ok {
				logForSelection(log.WarnLevel, "Cannot parse html into student council", s)
				return true
			}
			council.Collection = currentCollection
			councils = append(councils, council)
			councilsPerCollection[currentCollection]++
		}
		return true
	})
	if parseErr != nil {
		return nil, nil, parseErr
	}
	if len(councils) == 0 {
		return nil, nil, errors.New("no student councils found, the page layout probably changed")
	}
	// headers without councils are layout elements, not schools
	nonEmpty := make([]SVStudentCouncilCollection, 0, len(collections))
	for _, collection := range collections {
		if councilsPerCollection[collection.Name] > 0 {
			nonEmpty = append(nonEmpty, collection)
		}
	}
	return councils, nonEmpty, nil
}

// parseCouncilCard reads a card. The caption may hold a subtitle after a <br>, which is used as the description.
func parseCouncilCard(s *goquery.Selection) (SVStudentCouncil, bool) {
	caption := s.Find("figcaption").First()
	parts := []string{""}
	caption.Contents().Each(func(_ int, n *goquery.Selection) {
		if goquery.NodeName(n) == "br" {
			parts = append(parts, "")
		} else {
			parts[len(parts)-1] += n.Text()
		}
	})
	name := trimSpaces(parts[0])
	if name == "" {
		return SVStudentCouncil{}, false
	}
	council := SVStudentCouncil{Name: name}
	var subtitles []string
	for _, part := range parts[1:] {
		if part = trimSpaces(part); part != "" {
			subtitles = append(subtitles, part)
		}
	}
	if len(subtitles) > 0 {
		council.Description = null.StringFrom(strings.Join(subtitles, " "))
	}

	link := s.Find("figure a[href]").First()
	if link.Length() == 0 {
		link = s.Find("a[href]").First()
	}
	if href, ok := link.Attr("href"); ok {
		council.LinkUrl = absoluteSvUrl(href)
	}
	if src, ok := s.Find("img[src]").First().Attr("src"); ok {
		council.ImageUrl = absoluteSvUrl(src)
	}
	return council, true
}

// absoluteSvUrl resolves href against sv.tum.de and only accepts http(s) urls outside the current page
func absoluteSvUrl(href string) null.String {
	href = strings.TrimSpace(href)
	if href == "" || strings.HasPrefix(href, "#") {
		return null.String{}
	}
	parsed, err := url.Parse(href)
	if err != nil {
		log.WithError(err).WithField("href", href).Warn("Cannot parse student council url")
		return null.String{}
	}
	resolved := svBaseUrl.ResolveReference(parsed)
	if resolved.Scheme != "http" && resolved.Scheme != "https" {
		log.WithField("href", href).Warn("Ignoring student council url that is not http(s)")
		return null.String{}
	}
	return null.StringFrom(resolved.String())
}
