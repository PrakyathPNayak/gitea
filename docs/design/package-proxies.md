# Package proxies

A package proxy makes the registry of one user or organization a read-only cache of another registry. Clients use the normal registry URL of that owner. A package file is fetched on first use and then served from Gitea.

## Setup

- Only site admins, one `[packages.proxy.NAME]` section per proxy in `app.ini`. Users can't choose URLs.
- The owner should be used for nothing else. Uploads to a proxied registry are rejected.
- Outgoing requests follow `[security] ALLOWED_HOST_LIST` and `EGRESS_MODE`.

## Separate from other packages

- Upstream packages are never mixed into the registry of another owner on the server.
- This doesn't protect clients which use two registries at once. `pip --extra-index-url` takes the highest version from either one, so a public package can still replace a private one with the same name. Such clients need to pin each package to a registry, for example with `tool.uv.sources` or a separate `pip install` per registry.

## Index and files

- The index is asked for again after `INDEX_TTL`, so new, removed and yanked versions show up.
- Files are kept until someone deletes them, also when upstream removes them.
- A file is only stored if its hash matches the index.
- If upstream is down or no longer has a package, its stored files are listed. A registry which doesn't answer within 10 seconds isn't asked again for 30 seconds.

## Storage

- Files are normal packages of the owner, so permissions, quotas, cleanup rules and the package pages work as before.
- When a quota is exceeded, files are still passed on but not stored.
- No new tables.

## Supported types

- PyPI, for upstreams with the JSON index.
- Others need their own index and file handling. Container images also need upstream tokens and moving tags.

## Not covered

- Upstreams which need a login.
- One URL for local and upstream packages.
- Package descriptions, the index doesn't contain them.
- Setup in the web UI.

## Open questions

- Packages which upstream removed stay installable from the cache, also if they were removed for malware. Should removed packages be hidden, or deleted after some time?
