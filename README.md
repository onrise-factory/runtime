# runtime

The runtime is the orchestration layer of the ONRISE software factory. It is early and unreleased; related spec work lives at [csfs-dev/csfs](https://github.com/csfs-dev/csfs).

## Level 2 sandboxes have no SSH agent

A level 2 run never forwards the host's SSH agent into the sandbox, even if
one is available on the machine running the executor. A step that needs an
SSH agent inside the sandbox, such as a private Git dependency fetched over
SSH, does not work there.
