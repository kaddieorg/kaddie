{{- define "kaddie.tools.selectorLabels" -}}
app.kubernetes.io/name: kaddie-tools
{{- end -}}

{{- define "kaddie.tools.labels" -}}
{{ include "kaddie.tools.selectorLabels" . }}
{{ include "kaddie.labels" . }}
{{- end -}}

{{/* kaddie-tools chart refusals. Included from the Deployment. */}}
{{- define "kaddie.tools.validate" -}}
{{- $t := .Values.tools -}}
{{- if not $t.redactionKeySecretName -}}
{{- fail "tools.redactionKeySecretName is empty: name the Secret that holds the redaction key as hmacKey" -}}
{{- end -}}
{{- end -}}

{{/* The mount path of every volume of the pod. */}}
{{- define "kaddie.tools.mountPaths" -}}
{{- toJson (dict "config" "/etc/kaddie-tools" "sa-token" "/var/run/secrets/kubernetes.io/serviceaccount" "tls" "/var/run/secrets/kaddie/tls" "redaction-key" "/var/run/secrets/kaddie/redaction" "tmp" "/tmp") -}}
{{- end -}}

{{/*
config.yaml, the contract pkg/tools/config parses. It is JSON, which is
YAML: toJson quotes every key and escapes U+2028 and U+2029, so a key "<<"
is not a merge key and no text in tools.sources reads as a line break.
*/}}
{{- define "kaddie.tools.config" -}}
{{- $t := .Values.tools -}}
{{- $cfg := dict
  "clusterDomain" $t.clusterDomain
  "defaults" $t.defaults
  "sources" $t.sources
  "agentRead" (dict "ownership" .Values.agentRead.ownership)
  "proposals" (dict "expirySeconds" .Values.proposals.expirySeconds) -}}
{{- toPrettyJson $cfg -}}
{{- end -}}
