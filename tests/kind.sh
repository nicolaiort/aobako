#!/usr/bin/env bash
# Disposable single-node integration cluster. Run from the repository root.
set -euo pipefail
mode=${1:-disk}
[[ "$mode" == disk || "$mode" == s3 ]] || exit 2
export KIND_EXPERIMENTAL_PROVIDER=podman
work=$(mktemp -d)
export KUBECONFIG=$work/config
name=aobako-test-$mode-$$
export TEST_PASSWORD=$(openssl rand -hex 12) API_TOKEN=$(openssl rand -hex 24)
port=${PORT:-18081}
export BASE_URL=http://localhost:$port
hash=$(echo "$TEST_PASSWORD" | go run . hash)
cleanup() {
  for pid in $(jobs -pr); do kill "$pid" 2>/dev/null || true; done
  if [[ -f "$KUBECONFIG" ]]; then kind delete cluster --name "$name"; fi
  rm -rf "$work"
}
trap cleanup EXIT
kind create cluster --name "$name" --kubeconfig "$KUBECONFIG"
kubectl wait --for=create serviceaccount/default --timeout=90s
load_image() {
  podman image exists "$1" || podman pull "$1"
  podman save "$1" | podman exec -i "$name-control-plane" ctr -n k8s.io images import - >/dev/null
}
forward() {
  kubectl port-forward "${3:-svc}/$1" "$2" >"$work/$1.log" 2>&1 &
  local pid=$!
  for _ in {1..100}; do
    kill -0 "$pid" || break
    if grep -q 'Forwarding from' "$work/$1.log"; then return; fi
    sleep .2
  done
  cat "$work/$1.log"
  exit 1
}
load_image localhost/aobako:dev
values=()
if [[ "$mode" == s3 ]]; then
  pg=docker.io/library/postgres:17-alpine
  load_image "$pg"
  kubectl run pg --image="$pg" --env=POSTGRES_PASSWORD="$TEST_PASSWORD" --expose --port=5432
  rustfs=${RUSTFS_IMAGE:-docker.io/rustfs/rustfs:1.1.0}
  dex=ghcr.io/dexidp/dex:v2.46.1
  load_image "$rustfs"
  load_image "$dex"
  kubectl run rustfs --image="$rustfs" --port=9000 --expose \
    --env=RUSTFS_ACCESS_KEY=aobako --env=RUSTFS_SECRET_KEY="$TEST_PASSWORD" \
    --env=RUSTFS_VOLUMES=/data --env=RUSTFS_CONSOLE_ENABLE=false
  cat > "$work/dex.yaml" <<YAML
issuer: http://dex.default.svc.cluster.local:5556
storage: {type: memory}
web: {http: '0.0.0.0:5556'}
oauth2: {skipApprovalScreen: true}
staticClients:
- id: aobako
  secret: test-client
  name: Aobako
  redirectURIs: ['$BASE_URL/auth/callback']
enablePasswordDB: true
staticPasswords:
- email: preview@example.com
  hash: '$hash'
  username: preview
  userID: 08a8684b-db88-4b73-90a9-3cd1661f5466
YAML
  kubectl create configmap dex --from-file="$work/dex.yaml"
  kubectl run dex --image="$dex" --expose --port=5556 --overrides='{"spec":{"volumes":[{"name":"cfg","configMap":{"name":"dex"}}],"containers":[{"name":"dex","image":"ghcr.io/dexidp/dex:v2.46.1","args":["dex","serve","/cfg/dex.yaml"],"ports":[{"containerPort":5556}],"volumeMounts":[{"name":"cfg","mountPath":"/cfg"}]}]}}'
  kubectl wait --for=condition=ready pod/dex pod/rustfs --timeout=90s
  kubectl wait --for=condition=ready pod/pg --timeout=90s
  forward rustfs 19900:9000
  forward dex 15556:5556
  curl -fsS --retry 5 --retry-all-errors --aws-sigv4 aws:amz:us-east-1:s3 -u "aobako:$TEST_PASSWORD" -X PUT http://127.0.0.1:19900/previews
  export DEX_MAP='MAP dex.default.svc.cluster.local:5556 127.0.0.1:15556'
  values=(--set replicaCount=2 --set env.INITIAL_OWNER=oidc:preview@example.com --set storage.s3Bucket=previews --set env.S3_ENDPOINT=http://rustfs:9000 --set env.S3_REGION=us-east-1 --set env.OIDC_ISSUER=http://dex.default.svc.cluster.local:5556 --set env.OIDC_CLIENT_ID=aobako --set env.OIDC_EMAILS=preview@example.com)
else
  export TEST_FOOTER=1
  values+=(--set-string 'env.FOOTER_MARKDOWN=[Imprint](https://example.org/imprint/) · [Privacy](https://example.org/privacy/)')
fi
kubectl create secret generic aobako --from-literal=LOCAL_USERS="{\"alex\":\"$hash\"}" \
  --from-literal=DATABASE_URL="$(if [[ $mode == s3 ]]; then echo "postgres://postgres:$TEST_PASSWORD@pg:5432/postgres?sslmode=disable"; fi)" \
  --from-literal=LOCAL_PASSWORD_HASH="$hash" --from-literal=API_TOKEN="$API_TOKEN" --from-literal=S3_ACCESS_KEY=aobako --from-literal=S3_SECRET_KEY="$TEST_PASSWORD" --from-literal=OIDC_CLIENT_SECRET=test-client
helm install aobako chart --set baseURL="$BASE_URL" "${values[@]}"
kubectl rollout status deployment/aobako --timeout=90s
forward aobako "$port:80"
node tests/browser.cjs
if [[ "$mode" == s3 ]]; then
  read -ra pods <<< "$(kubectl get pods -l app.kubernetes.io/instance=aobako -o jsonpath='{.items[*].metadata.name}')"
  forward "${pods[0]}" 19081:8080 pod
  forward "${pods[1]}" 19082:8080 pod
  python3 tests/replicas.py
fi
