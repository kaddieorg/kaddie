/* The model's settings, out of kaddie-agent's ConfigMap. Loaded only when Settings, System asks. */
import { obj, str } from '../api/decode';
import type { ConfigMapItem } from '../api/k8s';
import { configOf } from './configYaml';

/** The model the agent calls. */
export interface LanguageModel {
  provider: string;
  model: string;
  endpoint: string;
}

export function languageModelOf(map: ConfigMapItem): LanguageModel {
  const llm = obj(configOf(map, 'kaddie-agent').llm);
  return { provider: str(llm.provider), model: str(llm.model), endpoint: str(llm.endpoint) };
}
