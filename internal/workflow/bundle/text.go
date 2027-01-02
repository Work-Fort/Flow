// SPDX-License-Identifier: Apache-2.0
package bundle

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"unicode"

	"github.com/Work-Fort/Flow/internal/domain"
)

var (
	errHidden   = errors.New("has a control, invisible or text direction character")
	errLink     = errors.New("has a link that is not a plain https link")
	errMarkup   = errors.New("has HTML or an image; only plain Markdown is allowed")
	errBadLink  = errors.New("must be an absolute https link with a host and no user or password")
	markdownURL = regexp.MustCompile(`https://[^\s<>()\[\]"']+`)
	tag         = regexp.MustCompile(`<[A-Za-z/!?]`)
	// linkTarget is where Markdown takes the address of a link from.
	linkTarget = regexp.MustCompile(`\](\(|:)[ \t\n]*<?[ \t]*`)
	// otherLink is what a reader may turn into a link that isn't https.
	otherLink = regexp.MustCompile(`(?i)[a-z][a-z0-9+.-]*://|\b(javascript|vbscript|data|blob|file|mailto|xmpp|tel):[^\s]|\bwww\.|[a-z0-9._+-]+@[a-z0-9-]+\.[a-z0-9]`)
)

// hidden reports whether s has a character that a person can't see or that changes the
// order of the others.
func hidden(s string, multiline bool) bool {
	return strings.ContainsFunc(s, func(r rune) bool {
		if r == '\uFE0F' || multiline && r == '\n' {
			return false
		}
		return unicode.In(r, unicode.Cc, unicode.Cf, unicode.Cs, unicode.Zl, unicode.Zp, unicode.Other_Default_Ignorable_Code_Point, unicode.Variation_Selector)
	})
}

// checkURL checks a link that a person can follow.
func checkURL(s string) error {
	u, err := url.Parse(s)
	if err != nil || !strings.HasPrefix(s, "https://") || u.Hostname() == "" || u.User != nil || strings.ContainsAny(s, " \\") {
		return errBadLink
	}
	return nil
}

// checkLinks refuses text with an address that isn't a good https link.
func checkLinks(s string) error {
	for _, u := range markdownURL.FindAllString(s, -1) {
		if checkURL(strings.TrimRight(u, ".,;:!?*_~`")) != nil {
			return errLink
		}
	}
	if otherLink.MatchString(markdownURL.ReplaceAllString(s, " ")) {
		return errLink
	}
	return nil
}

// checkMarkdown refuses HTML, images and unsafe links. It looks at the raw text and so
// refuses more than a Markdown reader would act on, such as HTML in a code block.
func checkMarkdown(s string) error {
	if tag.MatchString(strings.ReplaceAll(s, "<https://", " https://")) || strings.Contains(s, "![") {
		return errMarkup
	}
	for _, at := range linkTarget.FindAllStringIndex(s, -1) {
		if !strings.HasPrefix(s[at[1]:], "https://") {
			return errLink
		}
	}
	return checkLinks(s)
}

// checkPlaceholders checks the placeholders of a text in Flow's own grammar. With
// itemOnly it may only look up the item.
func checkPlaceholders(s string, itemOnly bool) error {
	t, err := domain.ParseRuleTemplate(s)
	if err != nil {
		return err
	}
	if !itemOnly {
		return nil
	}
	return ItemTemplate(t)
}

// ItemTemplate refuses a template that looks up something other than a part of the item.
func ItemTemplate(t *domain.RuleTemplate) error {
	for _, name := range t.Names() {
		if name[0] != "item" || len(name) < 2 {
			return fmt.Errorf("the placeholder {{%s}} is not about the item", strings.Join(name, "."))
		}
	}
	return nil
}

// checkWakePrompt checks the prompt of a timed wake, which knows two placeholders.
func checkWakePrompt(s string) error {
	s = strings.NewReplacer("{{work_item_id}}", "", "{{item.title}}", "").Replace(s)
	if strings.Contains(s, "{{") || strings.Contains(s, "}}") {
		return errors.New("may only use the placeholders {{work_item_id}} and {{item.title}}")
	}
	return nil
}
