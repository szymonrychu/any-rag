# Built by goreleaser (dockers_v2): each per-platform build context holds only
# that platform's prebuilt binary as <os>/<arch>/any-rag, so nothing runs here.
ARG DISTROLESS=gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab

FROM ${DISTROLESS}
ARG TARGETPLATFORM
ENV ANY_RAG_MODELS__CACHE_DIR=/home/nonroot/models
# .models is filled (checksum verified) by the goreleaser before hook and
# passed as extra_files.
COPY --chown=nonroot:nonroot .models /home/nonroot/models
COPY ${TARGETPLATFORM}/any-rag /usr/local/bin/any-rag
USER nonroot
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/any-rag"]
CMD ["serve"]
