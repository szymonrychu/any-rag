# Install from a release zip

Each release publishes one zip per platform (linux, darwin and windows on amd64 and arm64) and `checksums.txt` (SHA256) on the [releases page](https://github.com/szymonrychu/any-rag/releases). A zip holds the binary (`any-rag`, `any-rag.exe` on Windows), `LICENSE`, `README.md` and `THIRD_PARTY_NOTICES/`. Replace the version and platform below.

```sh
version=0.2.0
platform=linux_amd64
base=https://github.com/szymonrychu/any-rag/releases/download/v$version
curl -fsSLO "$base/any-rag_${version}_${platform}.zip"
curl -fsSLO "$base/checksums.txt"
```

Verify the checksum before unzipping (the check reads only the files that are present; `shasum -a 256 --check --ignore-missing` on macOS):

```sh
sha256sum --check --ignore-missing checksums.txt
```

Unzip, put the binary on your `PATH` and check it:

```sh
unzip "any-rag_${version}_${platform}.zip" -d any-rag-$version
install -m 0755 any-rag-$version/any-rag ~/.local/bin/any-rag
any-rag version
```

The binary needs no cgo and no runtime. The first embedding with the local MiniLM model downloads it once (`any-rag models pull`); the container image already has it baked in. CI unpacks the snapshot zips of every platform and checks contents, checksums and `any-rag version` (`mise run check:zips`).

Next: [pick a mode](README.md).
