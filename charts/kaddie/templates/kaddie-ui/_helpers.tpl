{{- define "kaddie.ui.selectorLabels" -}}
app.kubernetes.io/name: kaddie-ui
{{- end -}}

{{- define "kaddie.ui.labels" -}}
{{ include "kaddie.ui.selectorLabels" . }}
{{ include "kaddie.labels" . }}
{{- end -}}

{{- define "kaddie.ui.podTLS" -}}
{{- if eq .Values.ui.tls.terminateAt "pod" -}}true{{- end -}}
{{- end -}}

{{- define "kaddie.ui.portName" -}}
{{- if include "kaddie.ui.podTLS" . -}}https{{- else -}}http{{- end -}}
{{- end -}}

{{- define "kaddie.ui.validate" -}}
{{- $u := .Values.ui -}}
{{- if not $u.oidc.issuer -}}
{{- fail "ui.oidc.issuer is required when ui.enabled is true: set it to the issuer URL the kube-apiserver trusts" -}}
{{- end -}}
{{- if not (hasPrefix "https://" $u.oidc.issuer) -}}
{{- fail (printf "ui.oidc.issuer must be an https URL, got %q" $u.oidc.issuer) -}}
{{- end -}}
{{- if not $u.oidc.clientID -}}
{{- fail "ui.oidc.clientID is required when ui.enabled is true: set it to the OIDC client registered for kaddie-ui" -}}
{{- end -}}
{{- if not (has "openid" $u.oidc.scopes) -}}
{{- fail "ui.oidc.scopes must include openid" -}}
{{- end -}}
{{- if and $u.ingress.enabled (not $u.ingress.host) -}}
{{- fail "ui.ingress.host is required when ui.ingress.enabled is true" -}}
{{- end -}}
{{- end -}}

{{- define "kaddie.ui.mountPaths" -}}
{{- toJson (dict
  "config" "/etc/kaddie-ui"
  "oidc" "/var/run/secrets/kaddie/oidc"
  "oidc-ca" "/var/run/secrets/kaddie/oidc-ca"
  "sessions-token" "/var/run/secrets/kaddie/tokens"
  "kaddie-ca" "/var/run/secrets/kaddie/ca"
  "kube-ca" "/var/run/secrets/kaddie/kube-ca"
  "tls" "/var/run/secrets/kaddie/tls") -}}
{{- end -}}

{{- define "kaddie.ui.config" -}}
{{- $u := .Values.ui -}}
{{- $paths := include "kaddie.ui.mountPaths" . | fromJson -}}
{{- $oidc := dict "issuer" $u.oidc.issuer "clientID" $u.oidc.clientID "scopes" $u.oidc.scopes -}}
{{- if $u.oidc.clientSecretName -}}
{{- $_ := set $oidc "clientSecretFile" (printf "%s/clientSecret" (index $paths "oidc")) -}}
{{- $_ := set $oidc "clientSecretName" $u.oidc.clientSecretName -}}
{{- end -}}
{{- if $u.oidc.caSecretName -}}
{{- $_ := set $oidc "caFile" (printf "%s/ca.crt" (index $paths "oidc-ca")) -}}
{{- end -}}
{{- $cfg := dict
  "oidc" $oidc
  "sessionsURL" (printf "https://kaddie-sessions.%s.svc:%d" (include "kaddie.namespace" .) (int .Values.sessions.api.port))
  "inboxRefreshSeconds" $u.inboxRefreshSeconds
  "recurrenceThreshold" $u.recurrenceThreshold
  "maxConcurrentPreviews" $u.maxConcurrentPreviews
  "clientErrorReporting" $u.clientErrorReporting
  "agentRead" (dict "ownership" .Values.agentRead.ownership)
  "proposals" (dict "expirySeconds" .Values.proposals.expirySeconds)
  "tls" (dict "certFile" "" "keyFile" "") -}}
{{- if include "kaddie.ui.podTLS" . -}}
{{- $_ := set $cfg "tls" (dict "certFile" (printf "%s/tls.crt" $paths.tls) "keyFile" (printf "%s/tls.key" $paths.tls)) -}}
{{- end -}}
{{- toYaml $cfg -}}
{{- end -}}
