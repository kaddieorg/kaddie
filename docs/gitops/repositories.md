# Register a git repository

Kaddie reads a git repository and proposes changes to it once two things exist:
a credential for its git host, and an entry in `SREConfig/default`. Read
[what you must set up](README.md#what-you-must-set-up) on the git host first.

**A host other than `github.com` and `gitlab.com` also needs a kind.** Without
one, Kaddie reads the repository but opens no pull request. See
[Declare the kind of a private host](../deployment.md#declare-the-kind-of-a-private-host).

## Add a repository from kaddie-ui

1. Open **Settings**, then **Repositories**, and select **Add a repository**.
2. Fill in the address, the name and the target branch. The address starts with
   `https://`. `http://` is allowed only for a host in the cluster.
3. Create a token on the git host. See
   [Create the credential](../deployment.md#create-the-credential). To use a
   GitHub App instead, follow
   [Use a GitHub App](../tools.md#use-a-github-app) and skip step 4.
4. Add the token to the git credentials Secret with the command that the page
   shows. When a registered repository's host has a key, the Secret exists, and
   the page shows the command that adds a key. Otherwise it shows the command
   that creates the Secret first, and then the one that adds a key. Skip this
   step if the Secret has a key for the host, and its token can reach the new
   repository.

   The commands name the Secret that your install uses. If the page couldn't
   check the repositories, they name `kaddie-git-credentials`. If you set
   `gitCredentialsSecretName`, use that name then.
5. Select **Ask Kaddie**. The request goes into the message box, and you send
   it.
6. Review the proposal and apply it. It shows the whole entry, with the
   arguments of each deploy path.

The page never asks for the token. No one but you handles it.

The agent looks at your Argo CD and Flux objects to find the deploy paths. If
it can't read those kinds, it proposes read access first. It may propose better
deploy paths in a second proposal, once it can read the repository. To ask for
that later, open the repository on the page and select
**Change deploy paths**.

Registering a repository changes `SREConfig`. The operator who applies the
proposal needs `patch` on `sreconfigs`.

## Add a repository by hand

Add the token to the Secret, as in
[Create the credentials Secret](../tools.md#create-the-credentials-secret).
Then add the entry to `spec.repositories`:

```yaml
spec:
  repositories:
    - name: platform-apps
      url: https://git.example.com/acme/platform-apps
      targetBranch: main
      deployPaths:
        - name: shop
          path: apps/shop
          tool: Helm
          namespace: shop
          extraArgs: [--name-template=shop, --values=values-prod.yaml]
```

`extraArgs` holds every flag that your deploy tool passes. Without
`--name-template`, Helm uses the release name `release-name`, and the render
doesn't match the live objects.

With Kustomize, register the overlay that is deployed, not its base. Kaddie
finds the base when it renders the overlay:

```yaml
        - {name: shop-prod, path: apps/shop/overlays/prod, tool: Kustomize, namespace: shop}
        - {name: shop-staging, path: apps/shop/overlays/staging, tool: Kustomize, namespace: shop-staging}
```

## When `SREConfig` is in git

Kaddie registers the repository in the cluster at once, also when Argo CD or
Flux deploys `SREConfig/default`. The reconciler's next sync can remove the
entry again, because the manifest in git doesn't have it yet.

The agent follows up with a pull request that adds the entry to the manifest.
It can do so only when the manifest is in a registered repository. Otherwise it
tells you to add the entry by hand. If a sync removes the entry before the pull
request merges, ask Kaddie to register the repository again.

## Remove a repository

Nothing in Kaddie removes or renames an entry. You do it by hand.

First merge or close the open pull requests in that repository. Once the entry
is gone and kaddie-git-adapter has restarted, it no longer closes them. See
[What happens to an open pull request](../deployment.md#what-happens-to-an-open-pull-request).

**If a reconciler deploys `SREConfig/default`**, delete the entry from the
manifest in git, then merge and sync. An entry deleted only in the cluster
comes back at the next sync.

**Otherwise, delete the entry in the cluster:**

1. List the entries with their positions. The first position is 0.

   ```sh
   kubectl get sreconfig default -o json \
     | jq -r '.spec.repositories | to_entries[] | "\(.key) \(.value.name)"'
   ```

2. Delete the entry. This example removes `platform-apps` at position 1. The
   `test` makes the API server refuse the patch if another entry is there.

   ```sh
   kubectl patch sreconfig default --type json -p '[
     {"op": "test", "path": "/spec/repositories/1/name", "value": "platform-apps"},
     {"op": "remove", "path": "/spec/repositories/1"}
   ]'
   ```

Then clean up:

1. Close the open pull requests of the repository. kaddie-git-adapter leaves
   them open and marks their commits as failed.
2. Dismiss the proposals that still wait. kaddie-git-adapter pushes nothing to
   a repository that isn't registered.
3. If no other registered repository is on the same host, revoke the token on
   the git host and remove the host's key from the Secret.

To rename an entry, remove it and register the repository under the new name.
Proposals name the repository by its entry, so finish or dismiss the open ones
first.
