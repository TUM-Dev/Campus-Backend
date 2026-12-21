package newsspread

import (
	"fmt"
	"html"
	"net/url"
	"regexp"
	"strings"
)

// FormField represents a single name/value pair in an HTML form submission.
type FormField struct {
	Name  string
	Value string
}

// FormData is an ordered collection of form fields, preserving DOM order
// (required for CakePHP's hidden-fallback + checkbox submission semantics).
type FormData struct {
	Action string
	Method string
	Fields []FormField
}

// Set updates the last occurrence of name (or appends a new field if absent).
func (f *FormData) Set(name, value string) {
	for i := len(f.Fields) - 1; i >= 0; i-- {
		if f.Fields[i].Name == name {
			f.Fields[i].Value = value
			return
		}
	}
	f.Fields = append(f.Fields, FormField{Name: name, Value: value})
}

// ReplaceAll removes all existing occurrences of name and appends the given values.
func (f *FormData) ReplaceAll(name string, values ...string) {
	filtered := f.Fields[:0]
	for _, field := range f.Fields {
		if field.Name != name {
			filtered = append(filtered, field)
		}
	}
	f.Fields = filtered
	for _, v := range values {
		f.Fields = append(f.Fields, FormField{Name: name, Value: v})
	}
}

// Delete removes all occurrences of name.
func (f *FormData) Delete(name string) {
	f.ReplaceAll(name)
}

// Get returns the last value for name (matching PHP/CakePHP behavior for duplicate keys).
func (f *FormData) Get(name string) (string, bool) {
	for i := len(f.Fields) - 1; i >= 0; i-- {
		if f.Fields[i].Name == name {
			return f.Fields[i].Value, true
		}
	}
	return "", false
}

// Encode serializes the ordered fields as application/x-www-form-urlencoded.
func (f *FormData) Encode() string {
	var b strings.Builder
	for i, field := range f.Fields {
		if i > 0 {
			b.WriteByte('&')
		}
		b.WriteString(url.QueryEscape(field.Name))
		b.WriteByte('=')
		b.WriteString(url.QueryEscape(field.Value))
	}
	return b.String()
}

var (
	reHTMLComment = regexp.MustCompile(`(?s)<!--.*?-->`)
	reScriptBlock = regexp.MustCompile(`(?is)<script\b[^>]*>.*?</script>`)
	reFormBlock   = regexp.MustCompile(`(?is)<form\b([^>]*)>(.*?)</form>`)
	reAttr        = regexp.MustCompile(`(?is)([a-zA-Z0-9_:-]+)(?:\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'=<>` + "`" + `]+)))?`)
	reControl     = regexp.MustCompile(`(?is)<input\b([^>]*)>|<select\b([^>]*)>(.*?)</select>|<textarea\b([^>]*)>(.*?)</textarea>`)
	reOption      = regexp.MustCompile(`(?is)<option\b([^>]*)>(.*?)</option>`)
)

// ParseForm extracts a <form> from raw HTML. If formID is non-empty, it matches
// the form with id == formID; otherwise it parses the first form on the page.
func ParseForm(rawHTML, formID string) (*FormData, error) {
	cleaned := reHTMLComment.ReplaceAllString(rawHTML, "")
	cleaned = reScriptBlock.ReplaceAllString(cleaned, "")

	matches := reFormBlock.FindAllStringSubmatch(cleaned, -1)
	if len(matches) == 0 {
		return nil, fmt.Errorf("no <form> element found in HTML")
	}

	var chosen []string
	for _, m := range matches {
		attrs := parseAttrs(m[1])
		if formID == "" || attrs["id"] == formID {
			chosen = m
			break
		}
	}
	if chosen == nil {
		return nil, fmt.Errorf("form with id=%q not found in HTML", formID)
	}

	formAttrs := parseAttrs(chosen[1])
	fd := &FormData{
		Action: formAttrs["action"],
		Method: strings.ToUpper(formAttrs["method"]),
	}
	if fd.Method == "" {
		fd.Method = "POST"
	}

	for _, c := range reControl.FindAllStringSubmatch(chosen[2], -1) {
		switch {
		case c[1] != "":
			attrs := parseAttrs(c[1])
			name := attrs["name"]
			if name == "" {
				continue
			}
			if _, disabled := attrs["disabled"]; disabled {
				continue
			}
			switch strings.ToLower(attrs["type"]) {
			case "submit", "button", "reset", "image", "file":
				continue
			case "checkbox", "radio":
				if _, checked := attrs["checked"]; !checked {
					continue
				}
				val := attrs["value"]
				if val == "" {
					val = "on"
				}
				fd.Fields = append(fd.Fields, FormField{Name: name, Value: val})
			default:
				fd.Fields = append(fd.Fields, FormField{Name: name, Value: attrs["value"]})
			}
		case c[2] != "":
			attrs := parseAttrs(c[2])
			name := attrs["name"]
			if name == "" {
				continue
			}
			if _, disabled := attrs["disabled"]; disabled {
				continue
			}
			_, isMultiple := attrs["multiple"]
			var selectedVals []string
			var firstVal string
			hasFirst := false
			for _, o := range reOption.FindAllStringSubmatch(c[3], -1) {
				oAttrs := parseAttrs(o[1])
				val, hasVal := oAttrs["value"]
				if !hasVal {
					val = strings.TrimSpace(html.UnescapeString(o[2]))
				}
				if !hasFirst {
					firstVal = val
					hasFirst = true
				}
				if _, sel := oAttrs["selected"]; sel {
					selectedVals = append(selectedVals, val)
				}
			}
			if len(selectedVals) > 0 {
				for _, v := range selectedVals {
					fd.Fields = append(fd.Fields, FormField{Name: name, Value: v})
				}
			} else if !isMultiple && hasFirst {
				fd.Fields = append(fd.Fields, FormField{Name: name, Value: firstVal})
			}
		case c[4] != "":
			attrs := parseAttrs(c[4])
			name := attrs["name"]
			if name == "" {
				continue
			}
			if _, disabled := attrs["disabled"]; disabled {
				continue
			}
			fd.Fields = append(fd.Fields, FormField{Name: name, Value: html.UnescapeString(c[5])})
		}
	}
	return fd, nil
}

// FindPasswordInputName inspects HTML for the name attribute of an <input type="password">.
func FindPasswordInputName(rawHTML string) string {
	cleaned := reHTMLComment.ReplaceAllString(rawHTML, "")
	cleaned = reScriptBlock.ReplaceAllString(cleaned, "")
	for _, c := range reControl.FindAllStringSubmatch(cleaned, -1) {
		if c[1] == "" {
			continue
		}
		attrs := parseAttrs(c[1])
		if strings.EqualFold(attrs["type"], "password") && attrs["name"] != "" {
			return attrs["name"]
		}
	}
	return ""
}

func parseAttrs(attrStr string) map[string]string {
	out := make(map[string]string)
	for _, m := range reAttr.FindAllStringSubmatch(attrStr, -1) {
		val := m[2]
		if val == "" && m[3] != "" {
			val = m[3]
		}
		if val == "" && m[4] != "" {
			val = m[4]
		}
		out[strings.ToLower(m[1])] = html.UnescapeString(val)
	}
	return out
}
