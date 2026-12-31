{{- /*
The Secrets the installer creates (decision 14), each with its command. The
chart never creates them. This lists exactly the Secrets the rendered
Deployments mount, except those cert-manager issues; test/chart/notes_test.go
fails on any difference.
*/ -}}
{{- define "kaddie.installSecrets" -}}
{{- $existing := eq .Values.tls.mode "existing" -}}
{{- if .Values.agent.enabled }}

kaddie-agent needs the LLM API key in the Secret {{ .Values.agent.llmSecretName }}, key apiKey. Without it
kaddie-agent exits at startup and names the Secret. Create it once:

  kubectl -n kaddie-system create secret generic {{ .Values.agent.llmSecretName }} --from-literal=apiKey=<LLM API key>
{{- end }}
{{- if .Values.tools.enabled }}

kaddie-tools needs the redaction key Secret {{ .Values.tools.redactionKeySecretName }}. Without it kaddie-tools
exits at startup. Create it once, with 32 random bytes:

  kubectl -n kaddie-system create secret generic {{ .Values.tools.redactionKeySecretName }} --from-literal=hmacKey="$(openssl rand -base64 32)"
{{- end }}
{{- if or .Values.tools.enabled .Values.gitAdapter.enabled }}

To let the agent read git repositories and propose changes to them, create the
Secret {{ .Values.gitCredentialsSecretName }} with one key per git host. The key is the host
name, without a port. The Secret is optional, and kaddie-tools and
kaddie-git-adapter see a change to it without a restart:

  kubectl -n kaddie-system create secret generic {{ .Values.gitCredentialsSecretName }} --from-literal=<git host>=<token>
{{- end }}
{{- if .Values.tools.enabled }}
{{- include "kaddie.tools.sourceNotes" . }}
{{- end }}
{{- if and .Values.sessions.enabled (eq .Values.sessions.store.driver "custom") }}

The custom session store driver reads its credentials from the Secret
{{ .Values.sessions.store.custom.secretName }}. Create it with the keys your driver documents:

  kubectl -n kaddie-system create secret generic {{ .Values.sessions.store.custom.secretName }} --from-literal=<key>=<value>
{{- end }}
{{- if and .Values.sessions.enabled .Values.sessions.webhooks.enabled }}
{{- range .Values.sessions.webhooks.secrets }}

kaddie-sessions mounts the webhook Secret {{ . }}. A webhook SRETrigger with
auth.secretName: {{ . }} reads its key token (auth.type Bearer) or its key hmacKey
(auth.type HMAC). Until the Secret exists, every request to those paths is
refused. Create it once, and give the same value to the sender:

  kubectl -n kaddie-system create secret generic {{ . }} --from-literal=token="$(openssl rand -base64 32)"

For an HMAC trigger, name the key hmacKey in place of token.
{{- end }}

Senders reach kaddie-sessions on port {{ .Values.sessions.webhooks.port }}, through your ingress, at the Service
kaddie-sessions-webhooks.
{{- end }}
{{- if .Values.ui.enabled }}
{{- if .Values.ui.oidc.clientSecretName }}

kaddie-ui signs humans in as a confidential OIDC client. It needs the Secret
{{ .Values.ui.oidc.clientSecretName }} with the key clientSecret. kaddie-ui stays unready and names it
until it exists. Create it once:

  kubectl -n kaddie-system create secret generic {{ .Values.ui.oidc.clientSecretName }} --from-literal=clientSecret=<client secret>

For a public client, set ui.oidc.clientSecretName to "".
{{- end }}
{{- if .Values.ui.oidc.caSecretName }}

kaddie-ui trusts the issuer's CA from the Secret {{ .Values.ui.oidc.caSecretName }}, key ca.crt. Create it once:

  kubectl -n kaddie-system create secret generic {{ .Values.ui.oidc.caSecretName }} --from-file=ca.crt=<issuer CA bundle>
{{- end }}
{{- end }}
{{- if $existing }}

tls.mode is existing, so the chart renders no cert-manager object and you
create the in-cluster TLS Secrets: one kubernetes.io/tls Secret per server,
each also carrying ca.crt, and kaddie-ca holding only ca.crt. ca.crt is the CA
that signed every server certificate:
{{- if or .Values.agent.enabled .Values.ui.enabled }}

  kubectl -n kaddie-system create secret generic kaddie-ca --from-file=ca.crt=<CA certificate>
{{- end }}
{{- if .Values.sessions.enabled }}

  kubectl -n kaddie-system create secret tls kaddie-sessions-tls --cert=<kaddie-sessions certificate> --key=<its key>
{{- end }}
{{- if .Values.tools.enabled }}

  kubectl -n kaddie-system create secret tls kaddie-tools-tls --cert=<kaddie-tools certificate> --key=<its key>
{{- end }}
{{- if and .Values.ui.enabled (eq .Values.ui.tls.terminateAt "pod") }}

  kubectl -n kaddie-system create secret tls kaddie-ui-tls --cert=<kaddie-ui certificate> --key=<its key>
{{- end }}
{{- end }}
{{- end -}}
