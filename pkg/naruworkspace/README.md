# naru Machine provider

What an operator needs to run the package that serves interface 3 over naru's Machine API; the mapping is `api/workspace/v1alpha1/README.md` §Mapping onto naru's Machine API.

## Running against a real naru

`make conformance-naru-live` runs, as one registered caller, the lifecycle check of garamsh/naru#378's criterion 7 (create, stop, start, delete, and the workspace's names through naru-proxy) and then interface 3's suite. garam-bot reads the criterion's "URL alias" as the workspace's stable name; the run also checks a naru alias when given one.

The machine needs a checkout of this repository, Go, `make`, and network access to orch's Machine API and to naru-proxy.

### Once, before the run

1. Build the conformance image and push it to a registry the naru hosts pull from, as an OCI manifest: mvmd refuses a Docker manifest. Note the manifest digest the push prints.

   ```sh
   docker buildx build -f build/conformance.Dockerfile --provenance=false \
     --output type=image,name=<registry>/conformance:live,push=true,oci-mediatypes=true .
   ```

2. Have the naru operator write a one-time caller token for the caller `garam-bot` with `naructl caller token` into a file of mode 0600. It lives an hour by default.
3. For the alias check, have the operator grant `garam-bot` an alias domain outside the zone with `naructl`, and make a certificate and key for one hostname in it. No DNS record is needed: the run dials naru-proxy's address with the hostname as SNI.

### Run

Every file and directory is an absolute path.

```sh
export NARU_LIVE_URL=https://<orch host>:<port>        # without /machines/v1alpha1
export NARU_LIVE_ROOTS_FILE=/path/orch-ca.pem          # the only roots trusted for orch
export NARU_LIVE_TOKEN_FILE=/path/caller.token
export NARU_LIVE_STATE_DIR=/path/state                 # keeps the caller's key and certificate
export NARU_LIVE_ZONE=<orch's machine zone>
export NARU_LIVE_PROXY_ADDRESS=<naru-proxy host>:443
export NARU_LIVE_IMAGE=<registry>/conformance@sha256:<digest>
# The alias check: all three, or none.
export NARU_LIVE_ALIAS_HOSTNAME=<hostname>
export NARU_LIVE_ALIAS_CERT_FILE=/path/alias.crt       # leaf first
export NARU_LIVE_ALIAS_KEY_FILE=/path/alias.key
make conformance-naru-live 2>&1 | tee naru-live.log
```

Optional: `NARU_LIVE_PROXY_ROOTS_FILE` (the system's roots when unset), `NARU_LIVE_MEMORY_BYTES` (256 MiB) and `NARU_LIVE_ROOT_DISK_BYTES` (1 GiB).

The token file is read only while the state directory holds no certificate, so a second run with the same directory presents no token. `NARU_LIVE_TOKEN_FILE` must still be set. A token is spent by its first presentation: after a failed registration, get a new one. The state directory holds a private key; remove it when the evidence is recorded.

### What proves criterion 7

`--- PASS: TestLive/criterion7` in the output, with these lines in order; `grep -E 'criterion7|^ *--- |conformance-naru-live:' naru-live.log` selects them:

- `criterion7: create: workspace … is Running as Machine …`
- `criterion7: stable name m-<id>.<zone> answered through naru-proxy`
- `criterion7: alias <hostname> answered through naru-proxy with its certificate`
- `criterion7: stop: Stopped`
- `criterion7: start: Running, and stable name … answered again`, then the alias line again
- `criterion7: alias <hostname> deleted and no longer answers`
- `criterion7: delete: gone from the provider and the Machine API`
- `criterion7: PASS create stop start delete, stable-name=…, alias=<hostname>`

Without the alias variables the run prints `criterion7: alias: SKIPPED` and ends `alias=skipped`: the alias is then not shown.

The two parts report separately. `TestLive/interface3` writes files in the workspace, and a Bot's guarantees there need garamsh/naru#455 (no link followed) and garamsh/naru#488 (parent directories made): on a naru without them its file cases may fail while `TestLive/criterion7` passes. To run the lifecycle check alone:

```sh
go test ./pkg/naruworkspace/ -run '^TestLive$/^criterion7$' -v -count=1 -timeout 30m
```

The image runs as user 65532 and listens on port 7. naru's guest does not let a non-root process bind a port below 1024 until a coming mvmd change, so today the naru run uses a copy of the image whose user is `0:0`.
