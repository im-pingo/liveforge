{{/* Chart name, overridable with nameOverride. */}}
{{- define "liveforge.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/* Fully qualified release name. */}}
{{- define "liveforge.fullname" -}}
{{- if .Values.fullnameOverride }}
{{- .Values.fullnameOverride | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- $name := default .Chart.Name .Values.nameOverride }}
{{- if contains $name .Release.Name }}
{{- .Release.Name | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- printf "%s-%s" .Release.Name $name | trunc 63 | trimSuffix "-" }}
{{- end }}
{{- end }}
{{- end }}

{{- define "liveforge.chart" -}}
{{- printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/* Common labels applied to every resource. */}}
{{- define "liveforge.labels" -}}
helm.sh/chart: {{ include "liveforge.chart" . }}
{{ include "liveforge.selectorLabels" . }}
{{- if .Chart.AppVersion }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
{{- end }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{- define "liveforge.selectorLabels" -}}
app.kubernetes.io/name: {{ include "liveforge.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{- define "liveforge.serviceAccountName" -}}
{{- if .Values.serviceAccount.create }}
{{- default (include "liveforge.fullname" .) .Values.serviceAccount.name }}
{{- else }}
{{- default "default" .Values.serviceAccount.name }}
{{- end }}
{{- end }}

{{- define "liveforge.secretName" -}}
{{- if .Values.secrets.existingSecret }}
{{- .Values.secrets.existingSecret }}
{{- else }}
{{- printf "%s-credentials" (include "liveforge.fullname" .) }}
{{- end }}
{{- end }}

{{- define "liveforge.configMapName" -}}
{{- printf "%s-config" (include "liveforge.fullname" .) }}
{{- end }}

{{- define "liveforge.pvcName" -}}
{{- if .Values.persistence.existingClaim }}
{{- .Values.persistence.existingClaim }}
{{- else }}
{{- printf "%s-data" (include "liveforge.fullname" .) }}
{{- end }}
{{- end }}

{{- define "liveforge.image" -}}
{{- printf "%s:%s" .Values.image.repository (default .Chart.AppVersion .Values.image.tag) }}
{{- end }}

{{/* Port names and protocols for the Service and container ports. */}}
{{- define "liveforge.portName" -}}
{{- $names := dict "api" "api" "httpStream" "http-stream" "rtmp" "rtmp" "rtsp" "rtsp" "webrtc" "webrtc" "srt" "srt" "sip" "sip" "dvr" "dvr" "metrics" "metrics" }}
{{- get $names . }}
{{- end }}

{{- define "liveforge.portProtocol" -}}
{{- if or (eq . "srt") (eq . "sip") }}UDP{{ else }}TCP{{ end }}
{{- end }}
