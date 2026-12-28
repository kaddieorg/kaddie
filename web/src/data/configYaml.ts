/* config.yaml out of one of Kaddie's ConfigMaps. Loaded only when Settings asks: the YAML parser is most of
   its weight. */
import { parse } from 'yaml';

import { obj, type Obj } from '../api/decode';
import { ApiError } from '../api/errors';
import type { ConfigMapItem } from '../api/k8s';

export function configOf(map: ConfigMapItem, name: string): Obj {
  try {
    return obj(parse(map.data?.['config.yaml'] ?? ''));
  } catch {
    throw new ApiError(502, 'BadConfig', `config.yaml in the ConfigMap ${name} is not valid YAML.`);
  }
}
