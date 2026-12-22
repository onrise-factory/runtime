# runtime

The runtime is the orchestration layer of the ONRISE software factory. It is early and unreleased; related spec work lives at [csfs-dev/csfs](https://github.com/csfs-dev/csfs).

## Level 2 sandboxes have no SSH agent

A level 2 run never forwards the host's SSH agent into the sandbox, even if
one is available on the machine running the executor. A step that needs an
SSH agent inside the sandbox, such as a private Git dependency fetched over
SSH, does not work there.

## Level 2 sandboxes have no GitHub token either

A level 2 run also starts Claude Code and Codex with neither `GH_TOKEN` nor
`GITHUB_TOKEN` in their environment. Before the agent starts, the executor
also checks whether `sbx` has a stored GitHub secret that applies to the
sandbox it just created: the Docker Sandboxes proxy uses such a secret to
authenticate GitHub requests on the agent's behalf regardless of either
variable, including requests with no auth header at all. If one applies, or
the check cannot get a clear answer, the run stops with an error before the
agent starts, and the sandbox is removed.

To use level 2 with such a secret stored, remove it: `sbx secret rm github`
for a GitHub service secret, or `sbx secret rm --placeholder <placeholder>`
for a custom secret (`sbx secret ls` shows the scope and the placeholder);
add `--sandbox <sandbox>` to either command when the secret is scoped to a
sandbox. To keep a GitHub service secret for other sandboxes, remove it this
way and then `sbx secret set github --sandbox <other-sandbox>`.

Two limits: a registry secret (used to sign in to a package registry, not to
GitHub) never stops a run, and a secret stored after the agent has started is
not noticed — the check queries live state right before the agent starts, so
a secret stored earlier in the run is caught.
