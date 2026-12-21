{{/*
External tool sources (tools.sources). The chart doesn't check them:
config.yaml carries them as written and kaddie-tools checks each one, taking
a misconfigured source offline (ConfigInvalid). The templates here read the
entries defensively and never fail. The Deployment's source volumes and the
install notes both come from kaddie.tools.sourceMounts, so they can't
disagree.
*/}}

{{/* "true" when . is a Kubernetes object name (a DNS-1123 subdomain). */}}
{{- define "kaddie.tools.objectName" -}}
{{- if and (kindIs "string" .) (le (len .) 253) (regexMatch "^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$" .) }}true{{ end -}}
{{- end -}}

{{/*
Every source volume, in values order: [{source, dir, volume, role, name,
keys, text}]. dir is the mount path; the volume name is source-<last element
of dir>. An entry that isn't a mapping, or whose name breaks
^[a-z]([a-z0-9-]{0,22}[a-z0-9])?$, gets no volume; neither does a Secret or ConfigMap
name that isn't an object name, nor a directory an earlier volume took.
kaddie-tools (pkg/tools/config.Mounts) derives the same directories and takes
every source involved in a clash offline.
*/}}
{{- define "kaddie.tools.sourceMounts" -}}
{{- $out := list -}}
{{- $taken := dict -}}
{{- $sources := .Values.tools.sources -}}
{{- if not (kindIs "slice" $sources) }}{{ $sources = list }}{{ end -}}
{{- range $s := $sources -}}
{{- if kindIs "map" $s -}}
{{- $name := $s.name -}}
{{- if and (kindIs "string" $name) (regexMatch "^[a-z]([a-z0-9-]{0,22}[a-z0-9])?$" $name) -}}
{{- $dir := printf "/var/run/secrets/kaddie/sources/%s" $name -}}
{{- $tls := $s.tls -}}
{{- if not (kindIs "map" $tls) }}{{ $tls = dict }}{{ end -}}
{{- $mounts := list -}}
{{- if include "kaddie.tools.objectName" $s.secret -}}
{{- $keys := list -}}
{{- $auth := $s.auth -}}
{{- if and (kindIs "map" $auth) (kindIs "map" $auth.keys) -}}
{{- range $_, $k := $auth.keys -}}
{{- if kindIs "string" $k }}{{ $keys = append $keys $k }}{{ end -}}
{{- end -}}
{{- end -}}
{{- if kindIs "map" $s.headers -}}
{{- range $_, $v := $s.headers -}}
{{- if and (kindIs "map" $v) (kindIs "string" $v.secretKey) }}{{ $keys = append $keys $v.secretKey }}{{ end -}}
{{- end -}}
{{- end -}}
{{- $keys = uniq $keys -}}
{{- $text := printf "Tool source %s reads its credential from the Secret %s." $name $s.secret -}}
{{- if $keys -}}
{{- $text = printf "Tool source %s reads its credential from the Secret %s, %s %s." $name $s.secret (ternary "key" "keys" (eq (len $keys) 1)) (join ", " $keys) -}}
{{- end -}}
{{- $mounts = append $mounts (dict "dir" $dir "role" "secret" "name" $s.secret "keys" $keys "text" $text "volume" (dict "secret" (dict "secretName" $s.secret "optional" true))) -}}
{{- end -}}
{{- $ca := list (dict "key" "ca.crt" "path" "ca.crt") -}}
{{- if include "kaddie.tools.objectName" $tls.caConfigMap -}}
{{- $mounts = append $mounts (dict "dir" (printf "%s-ca" $dir) "role" "caConfigMap" "name" $tls.caConfigMap "volume" (dict "configMap" (dict "name" $tls.caConfigMap "optional" true "items" $ca))) -}}
{{- else if include "kaddie.tools.objectName" $tls.caSecret -}}
{{- $mounts = append $mounts (dict "dir" (printf "%s-ca" $dir) "role" "ca" "name" $tls.caSecret "text" (printf "Tool source %s trusts the CA bundle in the Secret %s, key ca.crt." $name $tls.caSecret) "volume" (dict "secret" (dict "secretName" $tls.caSecret "optional" true "items" $ca))) -}}
{{- end -}}
{{- if include "kaddie.tools.objectName" $tls.clientCertSecret -}}
{{- $pair := list (dict "key" "tls.crt" "path" "tls.crt") (dict "key" "tls.key" "path" "tls.key") -}}
{{- $mounts = append $mounts (dict "dir" (printf "%s-client" $dir) "role" "pair" "name" $tls.clientCertSecret "text" (printf "Tool source %s presents the client certificate in the kubernetes.io/tls Secret %s." $name $tls.clientCertSecret) "volume" (dict "secret" (dict "secretName" $tls.clientCertSecret "optional" true "items" $pair))) -}}
{{- end -}}
{{- range $m := $mounts -}}
{{- if not (hasKey $taken $m.dir) -}}
{{- $_ := set $taken $m.dir true -}}
{{- $out = append $out (merge $m (dict "source" $name)) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- toJson $out -}}
{{- end -}}

{{/*
Install notes for the Secrets and ConfigMaps the source volumes name. One
entry per Secret, even when several sources or roles share it.
*/}}
{{- define "kaddie.tools.sourceNotes" -}}
{{- $order := list -}}
{{- $info := dict -}}
{{- $configMaps := list -}}
{{- range $m := include "kaddie.tools.sourceMounts" . | fromJsonArray -}}
{{- if eq $m.role "caConfigMap" -}}
{{- $configMaps = append $configMaps (dict "source" $m.source "name" $m.name) -}}
{{- else -}}
{{- if not (hasKey $info $m.name) -}}
{{- $order = append $order $m.name -}}
{{- $_ := set $info $m.name (dict "text" list "keys" list "ca" false "pair" false) -}}
{{- end -}}
{{- $e := get $info $m.name -}}
{{- $_ := set $e "text" (append $e.text $m.text) -}}
{{- $_ := set $e "keys" (concat $e.keys ($m.keys | default list) | uniq) -}}
{{- if eq $m.role "ca" }}{{ $_ := set $e "ca" true }}{{ end -}}
{{- if eq $m.role "pair" }}{{ $_ := set $e "pair" true }}{{ end -}}
{{- end -}}
{{- end -}}
{{- range $name := $order -}}
{{- $e := get $info $name }}
{{ range $e.text }}
{{ . }}
{{- end }}
Until it exists, each source that uses it is unavailable and the others keep
working. Create it once:
{{ if and $e.pair (not $e.ca) (not $e.keys) }}
  kubectl -n kaddie-system create secret tls {{ $name }} --cert=<client certificate> --key=<its key>
{{- else }}
  kubectl -n kaddie-system create secret generic {{ $name }}
{{- range $k := $e.keys }} --from-literal={{ $k }}=<{{ $k }}>{{ end }}
{{- if $e.ca }} --from-file=ca.crt=<CA bundle>{{ end }}
{{- if $e.pair }} --from-file=tls.crt=<client certificate> --from-file=tls.key=<its key>{{ end }}
{{- end }}
{{- end }}
{{- range $c := $configMaps }}

Tool source {{ $c.source }} trusts the CA bundle in the ConfigMap {{ $c.name }}, key ca.crt.
Create it once:

  kubectl -n kaddie-system create configmap {{ $c.name }} --from-file=ca.crt=<CA bundle>
{{- end }}
{{- if .Values.tools.sources }}

A tool source's credential is the real limit on what the agent can read
through it. kaddie-tools offers every tool an mcp server lists, writes
included, so give each source a credential that can only read. See
docs/tools.md.
{{- end }}
{{- end -}}
