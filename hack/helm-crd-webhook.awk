# Kustomize emits the webhook-enabled CRDs. Gate the CA annotation and the
# legacy Milvus API when turning that YAML into a Helm template.
/^  name: / { milvus = ($2 == "milvuses.milvus.io") }

in_alpha && /^[^ ]|^  [^ ]/ {
    print "  {{- end }}"
    in_alpha = 0
}

# Omitting this version also lets the API server reject disabling conversion
# while v1alpha1 is still listed in status.storedVersions.
milvus && /^  - name: v1alpha1$/ {
    print "  {{- if .Values.enableWebhook }}"
    in_alpha = 1
}

/^    cert-manager\.io\/inject-ca-from:/ {
    print "    {{- if .Values.enableWebhook }}"
    print
    print "    {{- end }}"
    next
}

function end_conversion() {
    print "    {{- else }}"
    print "    strategy: None"
    print "    {{- end }}"
    in_conversion = 0
}

in_conversion && /^[^ ]|^  [^ ]/ { end_conversion() }

/^  conversion:$/ {
    print
    print "    {{- if .Values.enableWebhook }}"
    in_conversion = 1
    next
}

{ print }
END { if (in_conversion) end_conversion() }
