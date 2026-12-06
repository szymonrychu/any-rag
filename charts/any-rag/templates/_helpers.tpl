{{- define "any-rag.fullname" -}}
{{- if contains .Chart.Name .Release.Name -}}
{{- .Release.Name | trunc 63 | trimSuffix "-" -}}
{{- else -}}
{{- printf "%s-%s" .Release.Name .Chart.Name | trunc 63 | trimSuffix "-" -}}
{{- end -}}
{{- end -}}

{{- define "any-rag.labels" -}}
app.kubernetes.io/name: {{ .Chart.Name }}
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" }}
{{- end -}}

{{- define "any-rag.selectorLabels" -}}
app.kubernetes.io/name: {{ .Chart.Name }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end -}}

{{- define "any-rag.usesSqlite" -}}
{{- if eq .Values.database.driver "sqlite" }}true{{ end -}}
{{- end -}}

{{- define "any-rag.validate" -}}
{{- if and (eq .Values.database.driver "postgres") (not .Values.secretEnv.databaseUrl.secretName) -}}
{{- fail "database.driver postgres needs secretEnv.databaseUrl.secretName (a Secret holding the database URL)" -}}
{{- end -}}
{{- if eq (.Values.image.tag | default .Chart.AppVersion) "0.0.0" -}}
{{- fail "set image.tag to a released X.Y.Z when installing from a checkout (the OCI chart carries the right appVersion)" -}}
{{- end -}}
{{- if and (not .Values.insecure) (not (dig "auth" "oidc" "issuer" "" .Values.config)) -}}
{{- fail "set config.auth.oidc.issuer, or insecure: true for a private trial without auth" -}}
{{- end -}}
{{- if and .Values.ingress.enabled .Values.insecure (not (dig "auth" "oidc" "issuer" "" .Values.config)) -}}
{{- fail "ingress.enabled with insecure: true and no config.auth.oidc.issuer would publish an unauthenticated service" -}}
{{- end -}}
{{- if and (eq .Values.database.driver "sqlite") (gt (int .Values.replicaCount) 1) -}}
{{- fail "database.driver sqlite supports one replica; use postgres for replicaCount > 1" -}}
{{- end -}}
{{- end -}}
