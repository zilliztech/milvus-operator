# Kustomize emits the webhook-enabled CRDs. Gate the CA annotation and the
# contents of spec.conversion when turning that YAML into a Helm template.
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
