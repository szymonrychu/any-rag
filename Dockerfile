# Built by goreleaser (dockers_v2): the build context holds the prebuilt
# binaries as <os>/<arch>/any-rag, nothing is compiled here.
ARG DISTROLESS=gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab

# Model stage: runs on the build platform (the model files are architecture
# independent), so a foreign-arch image needs no emulation.
FROM --platform=$BUILDPLATFORM ${DISTROLESS} AS models
ARG BUILDPLATFORM
ENV ANY_RAG_MODELS__CACHE_DIR=/home/nonroot/models
COPY ${BUILDPLATFORM}/any-rag /any-rag
RUN ["/any-rag", "models", "pull"]

FROM ${DISTROLESS}
ARG TARGETPLATFORM
ENV ANY_RAG_MODELS__CACHE_DIR=/home/nonroot/models
COPY --from=models --chown=nonroot:nonroot /home/nonroot/models /home/nonroot/models
COPY ${TARGETPLATFORM}/any-rag /usr/local/bin/any-rag
USER nonroot
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/any-rag"]
CMD ["serve"]
