# Host GitHub runners with Cloud Run worker pools

This sample supports the tutorial [Host GitHub runners with Cloud Run worker pools](https://cloud.google.com/run/docs/tutorials/github-runner).

> [!CAUTION]
> Use `worker-pool-container` only with trusted workflows in private
> repositories. Workflow steps can still reach the metadata server and use the
> worker pool's service account, including its access to the runner secret.
> Give the worker pool a dedicated, least-privilege service account. The
> runner is ephemeral and has no `sudo` access.
>
> For stronger credential isolation using a GitHub App (so runner containers
> hold **zero** Secret Manager permissions), see [`jit-broker`](./jit-broker/README.md)
> and `worker-pool-jit-container`.

This code contains four folders:

 * `worker-pool-container`: the code used to build the PAT-authenticated container for the worker pool.
 * `worker-pool-jit-container`: hardened secretless runner container that requests single-use JIT configs from `jit-broker`.
 * `jit-broker`: internal-only Go Cloud Run service that holds the GitHub App private key and mints single-use JIT configs.
 * `autoscaler`: the code for the Cloud Run function which autoscales the pool.
