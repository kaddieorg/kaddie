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
{{- include "kaddie.tools.validateSources" . -}}
{{- end -}}

{{/* The mount path of every volume of the pod. */}}
{{- define "kaddie.tools.mountPaths" -}}
{{- toJson (dict "config" "/etc/kaddie-tools" "sa-token" "/var/run/secrets/kubernetes.io/serviceaccount" "tls" "/var/run/secrets/kaddie/tls" "redaction-key" "/var/run/secrets/kaddie/redaction" "tmp" "/tmp") -}}
{{- end -}}

{{/* config.yaml, the contract pkg/tools/config parses. */}}
{{- define "kaddie.tools.config" -}}
{{- $t := .Values.tools -}}
{{- $cfg := dict
  "clusterDomain" $t.clusterDomain
  "defaults" $t.defaults
  "sources" (include "kaddie.tools.renderedSources" . | fromJsonArray)
  "agentRead" (dict "ownership" .Values.agentRead.ownership)
  "proposals" (dict "expirySeconds" .Values.proposals.expirySeconds) -}}
{{- toYaml $cfg -}}
{{- end -}}
