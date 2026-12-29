{{/*
Shared helpers. Every object lives in the fixed namespace kaddie-system
(base §3.2), whatever namespace the Helm release itself is stored in.
*/}}

{{- define "kaddie.namespace" -}}kaddie-system{{- end -}}

{{- define "kaddie.labels" -}}
app.kubernetes.io/part-of: kaddie
app.kubernetes.io/managed-by: {{ .Release.Service }}
app.kubernetes.io/instance: {{ .Release.Name }}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" }}
{{- end -}}

{{/* Component ServiceAccounts, in the order the chart renders them. */}}
{{- define "kaddie.components" -}}
{{- toJson (list "kaddie-agent" "kaddie-sessions" "kaddie-tools" "kaddie-ui" "kaddie-git-adapter") -}}
{{- end -}}

{{/* Ports the Deployments, Services and NetworkPolicies share. */}}
{{- define "kaddie.metricsPort" -}}9090{{- end -}}
{{- define "kaddie.tools.apiPort" -}}8443{{- end -}}
{{- define "kaddie.ui.apiPort" -}}8443{{- end -}}

{{/* Tells a component that mounts the git credentials Secret its name, for messages. The binaries know the default. */}}
{{- define "kaddie.gitCredentialsSecretFlag" -}}
{{- if ne .Values.gitCredentialsSecretName "kaddie-git-credentials" -}}
- --git-credentials-secret={{ .Values.gitCredentialsSecretName }}
{{- end -}}
{{- end -}}

{{/* The ingress rule that admits the metrics scrape, shared by every NetworkPolicy. */}}
{{- define "kaddie.networkPolicy.metricsIngress" -}}
- from:
    - namespaceSelector:
        {{- toYaml .Values.networkPolicy.metricsNamespaceSelector | nindent 8 }}
  ports:
    - { protocol: TCP, port: {{ include "kaddie.metricsPort" . }} }
{{- end -}}
