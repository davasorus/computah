# computah runs against an external OpenAI-compatible model server. The
# agent executes shell commands, hooks, and git operations, so the image
# needs a real shell, git, and CA certificates. It must not be distroless.
#
# The binary is static (CGO_ENABLED=0). GoReleaser copies the target binary
# into the build context. Pin the base by digest. Dependabot updates it.
# No RUN instruction is needed, so the image builds without QEMU.
FROM docker.io/bitnami/git:2.56.1@sha256:2b1362dc07d060a51f514f8603d79fd7c92dae173b89df6823277e0075bc92d2

# bitnami/git provides bash, git, and CA certificates, and a non-root user
# with uid 1001. The base image sets HOME=/, which is not writable, so use
# /tmp for configuration and history. Mount a project at /work.
ARG TARGETPLATFORM
COPY ${TARGETPLATFORM}/computah /usr/local/bin/computah

ENV HOME=/tmp
WORKDIR /tmp
VOLUME ["/work"]
USER 1001

ENTRYPOINT ["/usr/local/bin/computah"]
