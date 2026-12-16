// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"errors"

	"github.com/Work-Fort/Flow/internal/domain"
)

// Every endpoint that names a project, vocabulary, template or instance takes
// its ID or its key. The helpers below turn such a reference into the ID: an
// ID wins over a key, and a reference that is neither is returned unchanged,
// so that the caller's own lookup reports it as not found. Handlers resolve
// the reference first, so the authorization check and the action see the
// same object.

func resolveRef(ctx context.Context, ref string,
	byID func(context.Context, string) error,
	byKey func(context.Context, string) (string, error),
) string {
	if ref == "" {
		return ref
	}
	if err := byID(ctx, ref); err == nil || !errors.Is(err, domain.ErrNotFound) {
		return ref
	}
	if id, err := byKey(ctx, ref); err == nil {
		return id
	}
	return ref
}

func templateIDOf(ctx context.Context, store domain.TemplateStore, ref string) string {
	return resolveRef(ctx, ref,
		func(ctx context.Context, id string) error { _, err := store.GetTemplate(ctx, id); return err },
		func(ctx context.Context, key string) (string, error) {
			t, err := store.GetTemplateByKey(ctx, key)
			if err != nil {
				return "", err
			}
			return t.ID, nil
		})
}

func instanceIDOf(ctx context.Context, store domain.InstanceStore, ref string) string {
	return resolveRef(ctx, ref,
		func(ctx context.Context, id string) error { _, err := store.GetInstance(ctx, id); return err },
		func(ctx context.Context, key string) (string, error) {
			i, err := store.GetInstanceByKey(ctx, key)
			if err != nil {
				return "", err
			}
			return i.ID, nil
		})
}

func projectIDOf(ctx context.Context, store domain.ProjectStore, ref string) string {
	return resolveRef(ctx, ref,
		func(ctx context.Context, id string) error { _, err := store.GetProject(ctx, id); return err },
		func(ctx context.Context, key string) (string, error) {
			p, err := store.GetProjectByKey(ctx, key)
			if err != nil {
				return "", err
			}
			return p.ID, nil
		})
}

func vocabularyIDOf(ctx context.Context, store domain.VocabularyStore, ref string) string {
	return resolveRef(ctx, ref,
		func(ctx context.Context, id string) error { _, err := store.GetVocabulary(ctx, id); return err },
		func(ctx context.Context, key string) (string, error) {
			v, err := store.GetVocabularyByKey(ctx, key)
			if err != nil {
				return "", err
			}
			return v.ID, nil
		})
}

// validKeyOrEmpty checks a key given in a request; empty means "derive one"
// on create and "keep it" on update.
func validKeyOrEmpty(key string) error {
	if key == "" {
		return nil
	}
	return domain.ValidateKey(key)
}
