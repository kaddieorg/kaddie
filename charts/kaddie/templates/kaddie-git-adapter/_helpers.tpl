{{- define "kaddie.gitAdapter.selectorLabels" -}}
app.kubernetes.io/name: kaddie-git-adapter
{{- end -}}

{{- define "kaddie.gitAdapter.labels" -}}
{{ include "kaddie.gitAdapter.selectorLabels" . }}
{{ include "kaddie.labels" . }}
{{- end -}}

{{/* The directory of the socket the two containers share. */}}
{{- define "kaddie.gitAdapter.socketDir" -}}/run/render{{- end -}}

{{/*
config.yaml, in the shape of the kaddie-git-adapter ConfigMap sample. Numbers
are cast to integers because Helm reads every YAML number as a float, and
toYaml would print 268435456 as 2.68435456e+08.
*/}}
{{- define "kaddie.gitAdapter.config" -}}
{{- $g := .Values.gitAdapter -}}
{{- $cfg := dict
  "limits" (dict
    "timeout" $g.limits.timeout
    "memory" $g.limits.memory
    "outputBytes" (int64 $g.limits.outputBytes)
    "objects" (int64 $g.limits.objects)
    "repoBytes" (int64 $g.limits.repoBytes)
    "repoFiles" (int64 $g.limits.repoFiles))
  "maxRequests" (int64 $g.maxRequests)
  "maxRenderBytes" (int64 $g.maxRenderBytes)
  "rerenderOnConfigChange" $g.rerenderOnConfigChange
  "sandboxSocket" (printf "%s/sock" (include "kaddie.gitAdapter.socketDir" .))
  "recheckIntervalMinutes" (int64 $g.recheckIntervalMinutes)
  "proposals" (dict "expirySeconds" (int64 .Values.proposals.expirySeconds))
  "hostKinds" $g.hostKinds -}}
{{- toYaml $cfg -}}
{{- end -}}
