#!/usr/bin/env bash
# Self-signed webhook certificates for clusters without cert-manager.
#
# Generates a throwaway CA and a serving certificate for the webhook
# Service, stores them in the Secret the manager Deployment mounts, and
# patches the CA bundle into the MutatingWebhookConfiguration. Demo-grade:
# no rotation, one-year validity. Use cert-manager for anything real.
set -euo pipefail

NAMESPACE=${NAMESPACE:-gangway-system}
SERVICE=${SERVICE:-gangway-webhook}
SECRET=${SECRET:-gangway-webhook-cert}
WEBHOOK_CONFIG=${WEBHOOK_CONFIG:-gangway-mutating-webhook}

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

openssl req -x509 -newkey rsa:2048 -nodes -days 365 \
  -keyout "$tmp/ca.key" -out "$tmp/ca.crt" \
  -subj "/CN=gangway-webhook-ca" >/dev/null 2>&1

openssl req -newkey rsa:2048 -nodes \
  -keyout "$tmp/tls.key" -out "$tmp/server.csr" \
  -subj "/CN=${SERVICE}.${NAMESPACE}.svc" >/dev/null 2>&1

cat > "$tmp/ext.cnf" <<EOF
subjectAltName=DNS:${SERVICE}.${NAMESPACE}.svc,DNS:${SERVICE}.${NAMESPACE}.svc.cluster.local
EOF

openssl x509 -req -in "$tmp/server.csr" -days 365 \
  -CA "$tmp/ca.crt" -CAkey "$tmp/ca.key" -CAcreateserial \
  -extfile "$tmp/ext.cnf" -out "$tmp/tls.crt" >/dev/null 2>&1

kubectl create namespace "$NAMESPACE" --dry-run=client -o yaml | kubectl apply -f -
kubectl -n "$NAMESPACE" create secret tls "$SECRET" \
  --cert="$tmp/tls.crt" --key="$tmp/tls.key" \
  --dry-run=client -o yaml | kubectl apply -f -

CA_BUNDLE=$(base64 < "$tmp/ca.crt" | tr -d '\n')
kubectl patch mutatingwebhookconfiguration "$WEBHOOK_CONFIG" --type=json -p \
  "[{\"op\": \"replace\", \"path\": \"/webhooks/0/clientConfig/caBundle\", \"value\": \"${CA_BUNDLE}\"}]"

echo "wrote Secret ${NAMESPACE}/${SECRET} and patched caBundle into ${WEBHOOK_CONFIG}"
