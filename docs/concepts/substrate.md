# 🧱 Run on Agent Substrate (optional)

By default every review and security scan runs as a Kubernetes Job. You can run them as [Agent Substrate](https://github.com/agent-substrate/substrate) actors instead. An actor runs in a gVisor sandbox. It holds no model key, no git token and no result token. It holds placeholders, and Substrate's egress gateway puts in the real value on the way out.

- **It is optional.** With nothing set up, every run is a Job, as before.
- **pergent.sh is only a client.** It does not install Substrate. Substrate must already run in the **same cluster** as pergent.sh, because its credential provider reads the Secrets of its own cluster only.
- **It was written against Substrate v1.0.1 and has not been run on a real Substrate yet.** This page says what pergent.sh does, not what was tested.
- Only reviews and security scans move. Readiness scans, graph builds and skill fetches stay Jobs.

## Set it up

**What the cluster needs**

- Substrate v1.0.1 with its Kubernetes features, a snapshot bucket and its credential provider.
- One atespace for pergent.sh, with pergent.sh's ServiceAccount as an editor.
- A WorkerPool with room for the actors.
- A grant that lets the atespace read Secrets of the Jobs namespace.
- Network paths between pergent.sh, Substrate and the hosts a run calls.
- Images with a digest.

**Steps, in order**

1. **Install Substrate v1.0.1** in the cluster. Follow its [operator install guide](https://github.com/agent-substrate/substrate/blob/v1.0.1/docs/guides/operator-install.md). Three things in it matter here:
   - **Feature gates.** Substrate's own kind script turns on `ClusterTrustBundle`, `ClusterTrustBundleProjection` and `PodCertificateRequest`, and serves `certificates.k8s.io/v1beta1`. Its comment says they are off by default on Kubernetes 1.36.
   - **The snapshot location.** The API server does not start without `--snapshot-location`, an object storage address such as `gs://BUCKET/PREFIX/`. The bucket must exist, and Substrate needs access to it. The install does not create it.
   - **The credential provider.** Select the one named `k8s.io` in the install command. It reads the Secrets of the cluster.

   The releases have no `ate-setup` binary. It runs from a checkout of v1.0.1, with Go. Without the image flags it builds every image and pushes it to your registry:

   ```bash
   git clone --depth 1 --branch v1.0.1 https://github.com/agent-substrate/substrate.git
   cd substrate
   go run ./cmd/ate-setup deploy ate-system \
     --image-repo ghcr.io/agent-substrate/substrate --image-tag v1.0.1 \
     --gcp-project-id=PROJECT --snapshot-transfer-gsa-name=NAME \
     --snapshot-location=gs://BUCKET/PREFIX/ \
     --credential-provider='{"name":"k8s.io"}' --sandbox-classes=gvisor
   ```

   This form is for GKE. `ate-setup` v1.0.1 asks for the project and the transfer account on every cluster that is not kind. On another cluster, install Substrate in the way your Substrate package describes, and set the 3 things above there. The operator install guide lists the other settings.

   To add the provider to a Substrate that is installed already, deploy only the gateway. Use the same image and provider flags, plus the other settings of that install:

   ```bash
   go run ./cmd/ate-setup deploy atenet \
     --image-repo ghcr.io/agent-substrate/substrate --image-tag v1.0.1 \
     --credential-provider='{"name":"k8s.io"}'
   ```

   Keep the gateway's `--egress-policy-cache-ttl` at its default of 10 seconds. Do not raise it (see [What is different for secrets](#what-is-different-for-secrets)).
2. **Get `kubectl-ate` v1.0.1.** It is attached to the Substrate v1.0.1 release on GitHub, for Linux and macOS, amd64 and arm64. Download the binary and its `.sha256` file, check it with `shasum -a 256 -c`, and put it on your `PATH` as `kubectl-ate`.
3. **Label pergent.sh's namespace**, so that it may call the Substrate API:

   ```bash
   kubectl label namespace pergent-sh ate.dev/api-access=true
   ```

4. **Create the atespace** and make pergent.sh's ServiceAccount an editor of it. Only a global owner may create an atespace. By default `kubectl ate` uses the shared `ate-client` ServiceAccount. For another identity, pass `--token-file` (see Substrate's [authentication guide](https://github.com/agent-substrate/substrate/blob/v1.0.1/docs/guides/authentication.md#people-running-kubectl-ate)).

   The ServiceAccount is named like the Helm release (`pergent-sh` for `helm install pergent-sh`), or `serviceAccount.name`. Read it with `kubectl -n pergent-sh get serviceaccount`.

   ```bash
   kubectl ate create atespace my-atespace
   ```

   ```yaml
   # policy.yaml
   metadata:
     name: default
   bindings:
   - role: editor
     members:
     - user:system:serviceaccount:pergent-sh:pergent-sh
   ```

   ```bash
   kubectl ate create access-policy -a my-atespace -f policy.yaml
   ```

5. **Create a WorkerPool.** Create its namespace first. Use the release image of the same version. A digest is better than the tag. Set `template.resources`, or Substrate sees each worker as unlimited and does not check capacity.

   ```bash
   kubectl create namespace my-workers
   ```

   ```yaml
   apiVersion: ate.dev/v1
   kind: WorkerPool
   metadata:
     name: my-pool
     namespace: my-workers
     labels:
       pool: my-pool          # the worker labels on the card match these
   spec:
     replicas: 2
     workerImage: ghcr.io/agent-substrate/substrate/ateworker-gvisor:v1.0.1
     sandboxClasses:
     - name: gvisor
     template:
       resources:
         requests: {cpu: "16", memory: 32Gi}
         limits: {cpu: "16", memory: 32Gi}
   ```

   The limits are the capacity of one worker. Each actor takes the limits of its template. With the defaults (`jobs.max_running` 5 and `security.max_running` 1) 6 actors can run together. At 2 CPU and 4Gi each that is 12 CPU and 24Gi. The example adds a margin, because the worker keeps some memory for itself. So one worker holds them all.
6. **Let the atespace read the Jobs namespace.** pergent.sh writes the Secret of each run in `jobs.namespace` (`pergent` in the install guide). The gateway reads it from there. Edit the policy of the credential provider, then restart the provider, which reads the policy only at startup:

   ```bash
   kubectl -n ate-system edit configmap k8s-credential-provider-namespace-policy
   ```

   Replace the line `policies: []` with:

   ```yaml
       policies:
       - atespace: my-atespace
         allowedNamespaces:
         - pergent
   ```

   ```bash
   kubectl -n ate-system rollout restart deployment/k8s-credential-provider
   ```

7. **Open the network paths:**

   | From | To | Why |
   | --- | --- | --- |
   | pergent.sh | the Substrate API, `api.ate-system.svc:443` | create and watch actors |
   | the workers | Substrate's egress gateway, and the cluster DNS | the only way out of an actor |
   | the egress gateway | the callback URL of pergent.sh | the actor gets its work and posts its result |
   | the egress gateway | the git host | the checkout of a review |
   | the egress gateway | the model provider | the model calls |

   The `jobEgress` and `securityJobEgress` NetworkPolicies do not apply to an actor. An empty `securityJobEgress.cidrs` still turns scans off, on Substrate too.

   **An in-cluster host must be written as `name.namespace.svc` or with its full name.** `name` or `name.namespace` alone doesn't resolve in an actor.
8. **Use one pergent.sh for each atespace.** pergent.sh deletes every `pergent-` actor in its atespace that has no open run of its own. A second pergent.sh in the same atespace would lose its actors.
9. **Check the images.** The default images work. If you set your own, both must be v0.16.0 or later with a digest before you turn Substrate on. The form is `repo:vX.Y.Z@sha256:<64 hex>`. v0.16.0 is the first pergent release with `actor-run`. Set `config.jobs.image` and `config.jobs.security_image` in the Helm values. Read a digest with `docker buildx imagetools inspect <image>:<tag>` or `crane digest <image>:<tag>`. Substrate pulls the images itself. The image pull Secret of the Jobs namespace does not apply, so the registry must let the workers pull.
10. **Fill in the card** (below), then set **Run on** for each repository and API client.

## The card

Open **Global settings** as an admin. The **Substrate** card has:

| Field | Default | What it is |
| --- | --- | --- |
| **Atespace** | none, required | The atespace pergent.sh is an editor of. |
| **Turn on Substrate** | off | The switch. |
| **Address** (under **Advanced**) | `api.ate-system.svc:443` | The Substrate API, as `host:port`. |
| **Callback URL** (under **Advanced**) | `callback_url` of the config | The URL an actor calls to reach pergent.sh. Its scheme (`http` or `https`) and port set the gateway rule. No query and no fragment. |
| **Worker labels** (under **Advanced**) | none | One `key=value` on each line, at most 10. Empty lets a run use any worker. |

The card also shows the **Jobs namespace**, as read-only text.

- **The switch lists every problem and stores nothing until all are solved.** It is refused when: a field is empty or does not parse; `jobs.image` or `jobs.security_image` has no digest or a tag older than v0.16.0; the token file is missing; the cluster has no Substrate CA; or `jobs.namespace` is the namespace of pergent.sh itself. With the switch off, **Save Substrate** stores incomplete fields. A value that does not parse is still refused.
- **Nothing to set in Helm or the config file, except the 2 images** (step 9). The chart always mounts the token, and the rest of the setup is on the card. pergent.sh starts without any of it.
- **The checks.** The switch checks everything above: the fields, the images, the token file, the CA and the Jobs namespace. A launch checks the image, the fields of the card, and that `jobs.namespace` is not the namespace of pergent.sh itself.
- A change of a field affects new runs only. A started run is watched and deleted at the address and atespace it started with.

**Run on.** Set **Run on** to **Substrate** in the Settings tab of a repository (its maintainers can) and in the Settings tab of an API client (admins only). **Jobs** is the default. The choice is offered only while the switch is on.

## Turn it off

Turn **Turn on Substrate** off. New runs are Jobs. Runs that started finish on Substrate. A started run never moves from Substrate to a Job, or back. The repository keeps its value, and its Settings tab shows **Substrate (turned off by an admin)**. Turn the switch on again and the repository runs on Substrate again.

A multi review that is already split keeps its reviewers and its judge on Substrate. Keep the workers, the atespace and the grant until they end.

## When Substrate is busy or does not answer

| Case | What pergent.sh does |
| --- | --- |
| No free worker | The run waits and is tried again every 30 seconds. There is no limit of time and no attempt is counted. A security scan goes back to `queued`. |
| Wrong address, or Substrate is down | A launch that gets no answer pauses all new starts on Substrate for a minute. The runs wait and are tried again. Only the pergent.sh log says so. |
| Any other error at launch | It counts as a failed attempt, as for a Job. After the last one the review fails with `pergent.sh couldn't start the review on Substrate`. The text of the error is for admins: on the review page, and in the pergent.sh log. For one reviewer of a multi review it is only in the log. |

## What is different for secrets

| | Job | Actor on Substrate |
| --- | --- | --- |
| Model key | In the environment of the pod | A placeholder. The gateway puts in the real key for the model host only. |
| Result token | In the environment of the pod | A placeholder. The gateway puts it in for the callback host only. |
| Git token | In the checkout container | A placeholder. The gateway puts in the git access for the git host. |

- The gateway rule names one exact host and port. A header goes out only there.
- **The git access is removed after the checkout and before the agent starts.** pergent.sh deletes the git rule, then the actor waits 15 seconds. With Substrate's default cache time of 10 seconds (`--egress-policy-cache-ttl`), the agent starts after the git access is gone. Don't raise it. If the rule cannot be removed, pergent.sh deletes the actor and the run fails.
- **The agent cannot read the model key. It can use it through the gateway while the run is alive,** for calls to the model host.
- **A model entry with no API key** gets a rule for its host with no key in it, so the gateway sends the model's requests on as they are. The actor still sends its placeholder in `Authorization`, and a server that takes no key normally ignores it.
- The Secrets and the inputs of a run are in the Jobs namespace. The bundle the actor downloads holds no secret.
- A security scan has no git rule.

## What refuses to start

A run on Substrate fails at launch in the cases below. The comment on the merge request says which one. An API review and a security scan say only that they couldn't start, and the pergent.sh log has the reason.

- a git, model or callback URL has an IP address as host (a rule needs a DNS name);
- a git host has the same host and port as the callback URL (both need the `Authorization` header, and Substrate allows one rule for a host and port);
- a model has the same host and port as the callback URL or a git host (the same reason). Only `anthropic` with no base URL sends its key in another header, `x-api-key`. With a base URL, pergent calls every provider as an OpenAI-compatible one, and the key goes in `Authorization`;
- two of those URLs share a host and port but not the scheme;
- a model entry with no API key has the same host and port as the callback URL or a git host (the gateway would add that rule's credential to the model's requests);
- a model provider other than `anthropic` or `openai` has no base URL. The message is `this model has no base URL; set one to run it on Substrate`. For `anthropic` and `openai` the host is `api.anthropic.com` and `api.openai.com`.

## Differences and known gaps

- A run always has a CPU and a memory limit. A limit that is not set becomes the larger of the request and the default Job limit (2 CPU and 4Gi).
- All capabilities are dropped, as for a Job. A template cannot say non-root user, no privilege escalation or read-only root filesystem. gVisor is the isolation.
- There is **no disk limit on the work directory**. A large change can fill the disk of a worker.
- A review's temporary files are in memory.
- A process that dies with no exit status shows as a deadline failure. An out of memory kill can show that way, or as a crash.
- **A log exists only after a step ended.** The actor posts the end of its log (32 KiB) when the checkout and the run end. There is no live log.
- **An https host with a certificate of a private CA fails.** The gateway trusts public roots only. Jobs are not affected.
- A model call that sends nothing for more than 5 minutes may be cut by the gateway.
- On a cluster whose DNS domain is not `cluster.local`, use full names for in-cluster hosts if pergent.sh can't read the domain from its own `/etc/resolv.conf`.
- Substrate has no deadline. pergent.sh keeps its own and deletes the actor. It also deletes an actor 5 minutes past its deadline.

## How pergent.sh reads the CA

pergent.sh does not ask for a CA. It reads the ClusterTrustBundle of the signer `servicedns.podcert.ate.dev/identity` (label `podcert.ate.dev/canarying=live`) through the Kubernetes API. It reads it again at least every hour and when a TLS check fails. It sends its token only over TLS to a server that this CA signed.

Kubernetes lets every ServiceAccount read ClusterTrustBundles through `system:cluster-trust-bundle-discovery`. If your cluster removed that binding, the card says that pergent.sh is not allowed to read the CA. Bind the role to the ServiceAccount of pergent.sh:

```bash
kubectl create clusterrolebinding pergent-sh-trust-bundles \
  --clusterrole=system:cluster-trust-bundle-discovery \
  --serviceaccount=pergent-sh:pergent-sh
```

## A public callback URL

If the callback URL is public, its route must also pass `/actors/`, next to `/runs/` and the other result routes. An actor calls `/actors/<name>/bundle` and `/actors/<name>/status`. See [HTTP routes](../reference/http-routes.md).

See also [What a Job can and cannot see](job-isolation.md).
