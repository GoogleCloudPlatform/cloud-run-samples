# Internal JIT Broker for GitHub Actions Cloud Run Worker Pools

This sample adds an **internal-only JIT credential broker** (`jit-broker`) and a matching **secretless runner container** (`../worker-pool-jit-container`) that isolate GitHub App private keys from GitHub Actions workflow containers.

## Why Use a JIT Broker?

When a runner container fetches a GitHub Personal Access Token or GitHub App private key directly from Secret Manager, the worker pool's runtime service account must hold `roles/secretmanager.secretAccessor`. Any workflow step running inside the container can reach the GCE metadata server as that service account and re-fetch the underlying secret.

The JIT Broker eliminates that exposure:

- **Zero Secret Manager access on runner containers:** `worker-pool-sa` holds only `roles/run.invoker` on the internal `jit-broker` service (plus `roles/logging.logWriter`).
- **Internal-only network boundary:** `jit-broker` enforces `--ingress=internal` and IAM authentication (`--no-allow-unauthenticated`). Worker pool instances reach it over **Direct VPC Egress** (`--vpc-egress=all-traffic`) on a subnet with **Private Google Access** and **Cloud NAT**.
- **Server-side policy enforcement:** `jit-broker` owns `GITHUB_ORG` (or `GITHUB_REPO`), `RUNNER_GROUP_ID`, and `RUNNER_LABELS` server-side and ignores caller input. It mints a short-lived, least-privilege GitHub App installation token and returns **only** a single-use `encoded_jit_config`.
- **Minimal attack surface:** Zero third-party Go dependencies compiled into a static binary running on `gcr.io/distroless/static-debian12:nonroot` (`UID 65532`).

## Architecture

```mermaid
graph TD
    subgraph GitHub["GitHub Organization or Repository"]
        Actions["GitHub Actions Workflows"]
        GitHubAPI["GitHub REST API"]
    end

    subgraph GCP["Google Cloud Project"]
        SM["Secret Manager: GitHub App Private Key (.pem)"]

        subgraph Network["VPC Subnet (Private Google Access + Cloud NAT)"]
            VPC["Direct VPC Egress (ALL_TRAFFIC)"]
        end

        subgraph BrokerPlane["Internal-Only JIT Broker (Cloud Run Service)"]
            Broker["jit-broker (Go distroless, ingress=internal, IAM auth)"]
        end

        subgraph WorkerPlane["Runner Worker Pool (No Public Ingress, Zero Secret Access)"]
            Worker["worker-pool-jit-container (USER 1001, no sudo)"]
        end
    end

    Worker -->|"1. GCE metadata OIDC token via VPC + PGA"| VPC
    VPC -->|"2. POST /jit-config (roles/run.invoker)"| Broker
    SM -.->|"Mounts .pem (jit-broker-sa only)"| Broker
    Broker -->|"3. RS256 JWT -> generate-jitconfig (via NAT)"| GitHubAPI
    Broker -.->|"4. Single-use encoded_jit_config"| Worker
    Worker -->|"5. ACTIONS_RUNNER_INPUT_JITCONFIG -> ./run.sh"| Actions
```

## GitHub App Permissions

Create and install a GitHub App on your target organization or repository:

- **Organization runners (`GITHUB_ORG`):** Organization permission `Self-hosted runners` (**Read and write**).
- **Repository runners (`GITHUB_REPO`):** Repository permission `Administration` (**Read and write**).
- Download the App's `.pem` private key and store it in Secret Manager.

## Environment Variables (`jit-broker`)

| Variable | Required | Default | Description |
| :--- | :---: | :--- | :--- |
| `GITHUB_ORG` | One of org/repo | — | Target GitHub organization slug (mutually exclusive with `GITHUB_REPO`). |
| `GITHUB_REPO` | One of org/repo | — | Target GitHub repository in `owner/repo` format (mutually exclusive with `GITHUB_ORG`). |
| `GITHUB_APP_ID` | Yes | — | Numeric GitHub App ID. |
| `GITHUB_APP_INSTALLATION_ID` | Yes | — | Numeric GitHub App installation ID. |
| `GITHUB_APP_PRIVATE_KEY_PATH` | No | `/secrets/github-app-private-key` | Path where the `.pem` secret is mounted (PKCS#1 or PKCS#8). |
| `RUNNER_GROUP_ID` | No | `1` | Numeric GitHub runner group ID. |
| `RUNNER_LABELS` | No | `self-hosted,cloud-run` | Comma-separated runner labels enforced server-side. |
| `GITHUB_API_URL` | No | `https://api.github.com` | HTTPS GitHub API base URL (supports GitHub Enterprise Server). |
| `PORT` | No | `8080` | Listening port. |

## Quick Deployment (`gcloud`)

1. **Create least-privilege service accounts & store the GitHub App `.pem` key:**
   ```bash
   export PROJECT_ID="your-project-id"
   export REGION="us-central1"
   export REPO="github-runners"
   export VPC_NETWORK="your-vpc"
   export VPC_SUBNET="your-subnet" # Must have Private Google Access + Cloud NAT

   gcloud iam service-accounts create jit-broker-sa --project="${PROJECT_ID}"
   gcloud iam service-accounts create worker-pool-sa --project="${PROJECT_ID}"

   gcloud secrets create github-app-private-key --project="${PROJECT_ID}"
   gcloud secrets versions add github-app-private-key \
     --project="${PROJECT_ID}" --data-file=/path/to/app-private-key.pem

   # Grant Secret Manager access ONLY to jit-broker-sa (never worker-pool-sa).
   gcloud secrets add-iam-policy-binding github-app-private-key \
     --project="${PROJECT_ID}" \
     --member="serviceAccount:jit-broker-sa@${PROJECT_ID}.iam.gserviceaccount.com" \
     --role="roles/secretmanager.secretAccessor"
   ```

2. **Build and push both images:**
   ```bash
   gcloud artifacts repositories create "${REPO}" \
     --repository-format=docker --location="${REGION}" --project="${PROJECT_ID}"

   gcloud builds submit ./github-runner/jit-broker \
     --project="${PROJECT_ID}" --region="${REGION}" \
     --tag="${REGION}-docker.pkg.dev/${PROJECT_ID}/${REPO}/jit-broker:v1"

   gcloud builds submit ./github-runner/worker-pool-jit-container \
     --project="${PROJECT_ID}" --region="${REGION}" \
     --tag="${REGION}-docker.pkg.dev/${PROJECT_ID}/${REPO}/worker-pool-jit:v1"
   ```

3. **Deploy the internal-only JIT Broker & grant `roles/run.invoker` to `worker-pool-sa`:**
   ```bash
   gcloud run deploy jit-broker \
     --project="${PROJECT_ID}" \
     --region="${REGION}" \
     --image="${REGION}-docker.pkg.dev/${PROJECT_ID}/${REPO}/jit-broker:v1" \
     --service-account="jit-broker-sa@${PROJECT_ID}.iam.gserviceaccount.com" \
     --ingress=internal \
     --no-allow-unauthenticated \
     --network="${VPC_NETWORK}" \
     --subnet="${VPC_SUBNET}" \
     --vpc-egress=all-traffic \
     --set-secrets="/secrets/github-app-private-key=github-app-private-key:latest" \
     --set-env-vars="^;^GITHUB_ORG=your-org;GITHUB_APP_ID=123456;GITHUB_APP_INSTALLATION_ID=78901234;RUNNER_LABELS=self-hosted,cloud-run"

   gcloud run services add-iam-policy-binding jit-broker \
     --project="${PROJECT_ID}" --region="${REGION}" \
     --member="serviceAccount:worker-pool-sa@${PROJECT_ID}.iam.gserviceaccount.com" \
     --role="roles/run.invoker"

   JIT_BROKER_URL="$(gcloud run services describe jit-broker \
     --project="${PROJECT_ID}" --region="${REGION}" --format='value(status.url)')"
   ```

4. **Deploy the Cloud Run Worker Pool (zero Secret Manager access):**
   ```bash
   gcloud beta run worker-pools deploy github-runner-pool \
     --project="${PROJECT_ID}" \
     --region="${REGION}" \
     --image="${REGION}-docker.pkg.dev/${PROJECT_ID}/${REPO}/worker-pool-jit:v1" \
     --service-account="worker-pool-sa@${PROJECT_ID}.iam.gserviceaccount.com" \
     --network="${VPC_NETWORK}" \
     --subnet="${VPC_SUBNET}" \
     --vpc-egress=all-traffic \
     --set-env-vars="JIT_BROKER_URL=${JIT_BROKER_URL}" \
     --instances=0
   ```

5. **Autoscale from `0 -> N -> 0`:** Pair the Worker Pool with [CREMA (Cloud Run External Metrics Autoscaling)](https://github.com/GoogleCloudPlatform/cloud-run-external-metrics-autoscaling) using the `github-runner` KEDA scaler, or with the webhook autoscaler in `../autoscaler`.

## Testing

```bash
cd github-runner/jit-broker
go test -race -v ./...
```
