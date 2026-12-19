#!/usr/bin/env bash
# Copyright 2026 Google LLC
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#     http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.

# Deploy a locally built grain image into a dedicated kind cluster, preserving
# the grain-data PVC across rebuilds. Invoked by `make run-in-kind`.

set -euo pipefail

CLUSTER="${KIND_CLUSTER:-grain}"
IMAGE="${IMAGE:-grain:dev}"
UI_PORT="${KIND_UI_PORT:-4242}"
DEFAULT_REPO="${KIND_DEFAULT_REPO:-}"
USER_EMAIL="${KIND_USER_EMAIL:-$(git config user.email 2>/dev/null || true)}"
NODE_PORT="30080"
CONTEXT="kind-${CLUSTER}"
MANIFEST="deploy/kubernetes/grain.yaml"

for cmd in docker kind kubectl; do
  if ! command -v "$cmd" >/dev/null 2>&1; then
    echo "run-in-kind: missing required tool: $cmd" >&2
    exit 1
  fi
done

if ! kind get clusters 2>/dev/null | grep -qx "$CLUSTER"; then
  echo "==> Creating kind cluster '${CLUSTER}' (UI bound to 127.0.0.1:${UI_PORT})"
  kind create cluster --name "$CLUSTER" --config - <<EOF
kind: Cluster
apiVersion: kind.x-k8s.io/v1alpha4
nodes:
  - role: control-plane
    extraPortMappings:
      - containerPort: ${NODE_PORT}
        hostPort: ${UI_PORT}
        listenAddress: "127.0.0.1"
        protocol: TCP
EOF
else
  echo "==> Reusing existing kind cluster '${CLUSTER}'"
fi

echo "==> Loading image '${IMAGE}' into kind cluster '${CLUSTER}'"
kind load docker-image "$IMAGE" --name "$CLUSTER"

ALREADY_DEPLOYED=0
if kubectl --context "$CONTEXT" -n grain get deployment grain >/dev/null 2>&1; then
  ALREADY_DEPLOYED=1
fi

echo "==> Applying ${MANIFEST} (image=${IMAGE})"
awk -v image="$IMAGE" -v repo="$DEFAULT_REPO" -v email="$USER_EMAIL" -v node_port="$NODE_PORT" '
  /^---$/ { in_svc = 0; in_grain_svc = 0 }
  /^kind: Service$/ { in_svc = 1 }
  in_svc && /^  name: grain$/ { in_grain_svc = 1 }
  {
    if (index($0, "image: docker.io/grainai/grain:main") > 0) {
      sub(/image: docker\.io\/grainai\/grain:main/, "image: " image)
    }
    if (index($0, "-default-target-repo=CHANGEME/CHANGEME") > 0) {
      if (repo == "") {
        next
      }
      sub(/CHANGEME\/CHANGEME/, repo)
    }
    if (index($0, "user:CHANGEME@example.com") > 0 && email != "") {
      sub(/user:CHANGEME@example\.com/, "user:" email)
    }
    if (in_grain_svc && /^  type: ClusterIP$/) {
      print "  type: NodePort"
      next
    }
    print
    if (in_grain_svc && /^      targetPort: http$/) {
      print "      nodePort: " node_port
    }
  }
' "$MANIFEST" | kubectl --context "$CONTEXT" apply -f -

if [ "$ALREADY_DEPLOYED" -eq 1 ]; then
  echo "==> Restarting deployment/grain to pick up '${IMAGE}' (keeping grain-data PVC)"
  kubectl --context "$CONTEXT" -n grain rollout restart deployment/grain
fi

echo "==> Waiting for deployment/grain to become ready"
kubectl --context "$CONTEXT" -n grain rollout status deployment/grain --timeout=5m

echo ""
echo "==> Grain is running in kind cluster '${CLUSTER}'"
echo "    UI:          http://127.0.0.1:${UI_PORT}"
if [ -n "$USER_EMAIL" ]; then
  echo "    Email:       ${USER_EMAIL}"
fi
echo "    Kubeconfig:  kubectl --context ${CONTEXT} -n grain get pods"
if ACCESS_CODE="$(kubectl --context "$CONTEXT" -n grain exec deploy/grain -- grain access-code -data-dir /data 2>/dev/null)"; then
  echo "    Access code: ${ACCESS_CODE}"
else
  echo "    Access code: kubectl --context ${CONTEXT} -n grain exec deploy/grain -- grain access-code -data-dir /data"
fi
