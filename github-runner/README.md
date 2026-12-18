# Host GitHub runners with Cloud Run worker pools

This sample supports the tutorial [Host GitHub runners with Cloud Run worker pools](https://cloud.google.com/run/docs/tutorials/github-runner).

> [!CAUTION]
> Use `worker-pool-container` only with trusted workflows in private
> repositories. Workflow steps can still reach the metadata server and use the
> worker pool's service account, including its access to the runner secret.
> Give the worker pool a dedicated, least-privilege service account. The
> runner is ephemeral and has no `sudo` access.

This code contains two folders:

 * `worker-pool-container`: the code used to build the container for the worker pool.
 * `autoscaler`: the code for the Cloud Run function which autoscales the pool.
