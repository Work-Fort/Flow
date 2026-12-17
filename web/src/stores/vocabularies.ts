// SPDX-License-Identifier: Apache-2.0
import { createResource } from '../lib/resource';
import { flowAPI } from '../client';

export interface Vocabulary {
  id: string;
  name: string;
  description?: string;
}

export function createVocabulariesStore() {
  const [vocabularies] = createResource<Vocabulary[]>(
    () => flowAPI.get<Vocabulary[]>('/v1/vocabularies')
  );
  return { vocabularies };
}
