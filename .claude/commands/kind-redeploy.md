---
description: Rebuild the image, load it into kind, and restart the deployment
allowed-tools: Bash(docker build:*), Bash(kind load:*), Bash(kind get:*), Bash(kubectl rollout:*), Bash(kubectl get:*), Bash(kubectl logs:*), Bash(curl:*), Read
---

Redeploy the current code into the local kind cluster.

kind runs its nodes as Docker containers and does not share the host Docker daemon,
so a rebuilt image is invisible to the cluster until it's explicitly loaded — every
time, not just the first. Skipping the load step silently redeploys the old image,
which looks like "my fix didn't work".

Steps:

```bash
docker build -t argus:latest .
kind load docker-image argus:latest --name argus-dev
kubectl rollout restart deployment/argus
kubectl rollout status deployment/argus --timeout=120s
```

Then verify, don't assume:

```bash
kubectl get pods -l app=argus
curl -sS localhost:8080/healthz
```

(`/healthz` needs `kubectl port-forward svc/argus 8080:8080` running — check whether
it already is before starting another one.)

If the rollout doesn't go ready, pull the logs (`kubectl logs deployment/argus
--tail=50`) and tell me what it says rather than retrying blindly. Common causes: the
cluster isn't running (`kind get clusters`), `k8s/secret.yaml` was never applied, or
Ollama isn't reachable at `OLLAMA_BASE_URL`.

$ARGUMENTS
