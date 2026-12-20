{{/*
External tool sources (tools.sources). values.schema.json checks each entry's
shape; the checks here are the cross-field ones the schema can't express. The
Deployment's volumes, config.yaml and the install notes are all derived from
kaddie.tools.sourceMounts, so they can't disagree.
*/}}

{{/* The directory one source's files mount under. */}}
{{- define "kaddie.tools.sourceDir" -}}
/var/run/secrets/kaddie/sources/{{ . }}
{{- end -}}

{{/*
Every source volume, in values order: [{source, dir, volume}]. dir is the
mount path; the volume name is source-<last element of dir>.
*/}}
{{- define "kaddie.tools.sourceMounts" -}}
{{- $out := list -}}
{{- range $s := .Values.tools.sources -}}
{{- $dir := include "kaddie.tools.sourceDir" $s.name -}}
{{- $tls := $s.tls | default dict -}}
{{- if $s.secret -}}
{{- $out = append $out (dict "source" $s.name "dir" $dir "volume" (dict "secret" (dict "secretName" $s.secret "optional" true))) -}}
{{- end -}}
{{- $ca := list (dict "key" "ca.crt" "path" "ca.crt") -}}
{{- if $tls.caConfigMap -}}
{{- $out = append $out (dict "source" $s.name "dir" (printf "%s-ca" $dir) "volume" (dict "configMap" (dict "name" $tls.caConfigMap "optional" true "items" $ca))) -}}
{{- else if $tls.caSecret -}}
{{- $out = append $out (dict "source" $s.name "dir" (printf "%s-ca" $dir) "volume" (dict "secret" (dict "secretName" $tls.caSecret "optional" true "items" $ca))) -}}
{{- end -}}
{{- if $tls.clientCertSecret -}}
{{- $pair := list (dict "key" "tls.crt" "path" "tls.crt") (dict "key" "tls.key" "path" "tls.key") -}}
{{- $out = append $out (dict "source" $s.name "dir" (printf "%s-client" $dir) "volume" (dict "secret" (dict "secretName" $tls.clientCertSecret "optional" true "items" $pair))) -}}
{{- end -}}
{{- end -}}
{{- toJson $out -}}
{{- end -}}

{{/* The sources as config.yaml carries them: resolved paths, full limits. */}}
{{- define "kaddie.tools.renderedSources" -}}
{{- $t := .Values.tools -}}
{{- $out := list -}}
{{- range $s := $t.sources -}}
{{- $dir := include "kaddie.tools.sourceDir" $s.name -}}
{{- $r := dict "name" $s.name "type" $s.type "enabled" (ternary $s.enabled true (hasKey $s "enabled")) "url" $s.url -}}
{{- if $s.secret -}}
{{- $_ := set $r "secretDir" $dir -}}
{{- end -}}
{{- $_ := set $r "auth" ($s.auth | default (dict "type" "none")) -}}
{{- with $s.headers -}}
{{- $_ := set $r "headers" . -}}
{{- end -}}
{{- $tls := $s.tls | default dict -}}
{{- $files := dict -}}
{{- if or $tls.caConfigMap $tls.caSecret -}}
{{- $_ := set $files "caFile" (printf "%s-ca/ca.crt" $dir) -}}
{{- end -}}
{{- if $tls.clientCertSecret -}}
{{- $_ := set $files "clientCertDir" (printf "%s-client" $dir) -}}
{{- end -}}
{{- if $files -}}
{{- $_ := set $r "tls" $files -}}
{{- end -}}
{{- $_ := set $r "limits" (mergeOverwrite (deepCopy $t.defaults.limits) ($s.limits | default dict)) -}}
{{- with $s.tools -}}
{{- $_ := set $r "tools" . -}}
{{- end -}}
{{- $out = append $out $r -}}
{{- end -}}
{{- toJson $out -}}
{{- end -}}

{{/* Cross-field refusals (kaddie-tools tab §5.3 step 2). */}}
{{- define "kaddie.tools.validateSources" -}}
{{- $t := .Values.tools -}}
{{- $names := dict -}}
{{- range $i, $s := $t.sources -}}
{{- $at := printf "tools.sources[%d] (%s)" $i $s.name -}}
{{- if hasKey $names $s.name -}}
{{- fail (printf "%s: tools.sources[%v] already has the name %s; source names must be unique" $at (get $names $s.name) $s.name) -}}
{{- end -}}
{{- $_ := set $names $s.name $i -}}
{{- $u := urlParse $s.url -}}
{{- $host := lower (regexReplaceAll ":[0-9]+$" $u.host "") -}}
{{- if and (eq $u.scheme "http") (not (or (hasSuffix ".svc" $host) (hasSuffix (printf ".svc.%s" $t.clusterDomain) $host))) -}}
{{- fail (printf "%s.url: http:// is allowed only for an in-cluster host ending in .svc or .svc.%s, and %s is not one; use https://" $at $t.clusterDomain $host) -}}
{{- end -}}
{{- range $h, $v := $s.headers -}}
{{- if and $v.secretKey (not $s.secret) -}}
{{- fail (printf "%s.headers.%s: secretKey %s names a key in the source's secret, but the source sets no secret" $at $h $v.secretKey) -}}
{{- end -}}
{{- end -}}
{{- if eq $s.type "http" -}}
{{- include "kaddie.tools.validateHTTPTools" (dict "at" $at "source" $s) -}}
{{- end -}}
{{- if eq $s.type "mcp" -}}
{{- $seen := dict -}}
{{- range $j, $tool := $s.tools -}}
{{- $wire := printf "%s__%s" $s.name (regexReplaceAll "[^A-Za-z0-9_-]" $tool.name "-") -}}
{{- if hasKey $seen $wire -}}
{{- fail (printf "%s.tools[%d]: tools[%v] already overrides the tool with the wire name %s; give each tool one entry" $at $j (get $seen $wire) $wire) -}}
{{- end -}}
{{- $_ := set $seen $wire $j -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- $dirs := dict -}}
{{- range $m := include "kaddie.tools.sourceMounts" . | fromJsonArray -}}
{{- if hasKey $dirs $m.dir -}}
{{- fail (printf "tools.sources: sources %s and %s both mount files at %s/; rename one of them" (get $dirs $m.dir) $m.source $m.dir) -}}
{{- end -}}
{{- $_ := set $dirs $m.dir $m.source -}}
{{- end -}}
{{- end -}}

{{/*
The http request rules of kaddie-tools tab §7.3, and wire names (§9.2):
<source>__<tool> with characters outside [A-Za-z0-9_-] mapped to -, at most
64 characters and unique.
*/}}
{{- define "kaddie.tools.validateHTTPTools" -}}
{{- $s := .source -}}
{{- $wires := dict -}}
{{- range $j, $tool := $s.tools -}}
{{- $at := printf "%s.tools[%d] (%s)" $.at $j $tool.name -}}
{{- $wire := printf "%s__%s" $s.name (regexReplaceAll "[^A-Za-z0-9_-]" $tool.name "-") -}}
{{- if gt (len $wire) 64 -}}
{{- fail (printf "%s: the wire name %s is %d characters, over the limit of 64; shorten the source or tool name" $at $wire (len $wire)) -}}
{{- end -}}
{{- if hasKey $wires $wire -}}
{{- fail (printf "%s: tools[%v] has the same wire name %s; tool names must differ after characters outside [A-Za-z0-9_-] become -" $at (get $wires $wire) $wire) -}}
{{- end -}}
{{- $_ := set $wires $wire $j -}}
{{- if lt (len (splitList "" (trim $tool.description))) 20 -}}
{{- fail (printf "%s.description: %q is under 20 characters once trimmed; say what the tool returns" $at (trim $tool.description)) -}}
{{- end -}}
{{- $inputs := $tool.inputs | default dict -}}
{{- $required := $tool.required | default list -}}
{{- range $r := $required -}}
{{- if not (hasKey $inputs $r) -}}
{{- fail (printf "%s.required: %s is not one of the tool's inputs" $at $r) -}}
{{- end -}}
{{- end -}}
{{- $path := $tool.request.path -}}
{{- $pathParams := $tool.request.pathParams | default dict -}}
{{- $placeholders := dict -}}
{{- range $p := regexFindAll "\\{[^{}]*\\}" $path -1 -}}
{{- $_ := set $placeholders (trimSuffix "}" (trimPrefix "{" $p)) true -}}
{{- end -}}
{{- if regexMatch "[{}]" (regexReplaceAll "\\{[^{}]*\\}" $path "") -}}
{{- fail (printf "%s.request.path: %s has an unmatched { or }" $at $path) -}}
{{- end -}}
{{- range $p, $_ := $placeholders -}}
{{- if not (hasKey $pathParams $p) -}}
{{- fail (printf "%s.request.path: the placeholder {%s} has no pathParams entry" $at $p) -}}
{{- end -}}
{{- end -}}
{{- $used := dict -}}
{{- range $p, $ref := $pathParams -}}
{{- if not (hasKey $placeholders $p) -}}
{{- fail (printf "%s.request.pathParams.%s: path %s has no {%s} placeholder" $at $p $path $p) -}}
{{- end -}}
{{- if $ref.input -}}
{{- if not (has $ref.input $required) -}}
{{- fail (printf "%s.request.pathParams.%s: input %s fills a path segment, so it must be listed in required" $at $p $ref.input) -}}
{{- end -}}
{{- if eq (get (get $inputs $ref.input | default dict) "type") "array" -}}
{{- fail (printf "%s.request.pathParams.%s: input %s is an array, and a path segment takes one value" $at $p $ref.input) -}}
{{- end -}}
{{- else if and (hasKey $ref "value") (has (toString $ref.value) (list "" "." "..")) -}}
{{- fail (printf "%s.request.pathParams.%s: the value %q can't be a path segment; a segment can't be empty, \".\" or \"..\"" $at $p (toString $ref.value)) -}}
{{- end -}}
{{- end -}}
{{- range $kind, $params := dict "pathParams" $pathParams "queryParams" ($tool.request.queryParams | default dict) -}}
{{- range $p, $ref := $params -}}
{{- if $ref.input -}}
{{- if not (hasKey $inputs $ref.input) -}}
{{- fail (printf "%s.request.%s.%s: input %s is not declared under inputs" $at $kind $p $ref.input) -}}
{{- end -}}
{{- $_ := set $used $ref.input true -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- range $in, $_ := $inputs -}}
{{- if not (hasKey $used $in) -}}
{{- fail (printf "%s.inputs.%s: the input is never sent; reference it from request.pathParams or request.queryParams, or remove it" $at $in) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}

{{/*
Install notes for the Secrets and ConfigMaps the sources name. One entry per
Secret, even when several sources or roles share it.
*/}}
{{- define "kaddie.tools.sourceNotes" -}}
{{- $order := list -}}
{{- $info := dict -}}
{{- $configMaps := list -}}
{{- range $s := .Values.tools.sources -}}
{{- $tls := $s.tls | default dict -}}
{{- $roles := list -}}
{{- if $s.secret -}}
{{- $keys := list -}}
{{- range $_, $k := ($s.auth | default dict).keys -}}
{{- $keys = append $keys $k -}}
{{- end -}}
{{- range $h, $v := $s.headers -}}
{{- if $v.secretKey -}}
{{- $keys = append $keys $v.secretKey -}}
{{- end -}}
{{- end -}}
{{- $text := printf "Tool source %s reads its credential from the Secret %s." $s.name $s.secret -}}
{{- if $keys -}}
{{- $text = printf "Tool source %s reads its credential from the Secret %s, %s %s." $s.name $s.secret (ternary "key" "keys" (eq (len (uniq $keys)) 1)) (join ", " (uniq $keys)) -}}
{{- end -}}
{{- $roles = append $roles (dict "secret" $s.secret "keys" $keys "text" $text) -}}
{{- end -}}
{{- if $tls.caSecret -}}
{{- $roles = append $roles (dict "secret" $tls.caSecret "ca" true "text" (printf "Tool source %s trusts the CA bundle in the Secret %s, key ca.crt." $s.name $tls.caSecret)) -}}
{{- end -}}
{{- if $tls.clientCertSecret -}}
{{- $roles = append $roles (dict "secret" $tls.clientCertSecret "pair" true "text" (printf "Tool source %s presents the client certificate in the kubernetes.io/tls Secret %s." $s.name $tls.clientCertSecret)) -}}
{{- end -}}
{{- range $r := $roles -}}
{{- if not (hasKey $info $r.secret) -}}
{{- $order = append $order $r.secret -}}
{{- $_ := set $info $r.secret (dict "text" list "keys" list "ca" false "pair" false) -}}
{{- end -}}
{{- $e := get $info $r.secret -}}
{{- $_ := set $e "text" (append $e.text $r.text) -}}
{{- $_ := set $e "keys" (concat $e.keys ($r.keys | default list) | uniq) -}}
{{- if $r.ca }}{{ $_ := set $e "ca" true }}{{ end -}}
{{- if $r.pair }}{{ $_ := set $e "pair" true }}{{ end -}}
{{- end -}}
{{- if $tls.caConfigMap -}}
{{- $configMaps = append $configMaps (dict "source" $s.name "name" $tls.caConfigMap) -}}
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
