# crev image
#
# Analyzers present in the default image (optional at runtime: a missing
# binary is a skip, not a review failure):
#   clang-tidy, clang-format, cppcheck, ruff, mypy, semgrep
#
# Analyzers that need a language-specific image. They are not installed
# unless the matching build-arg is 1. An operator who expects clippy or
# go vet in this default image will get a doctor SKIP, not findings:
#   clippy, rustfmt                    — WITH_RUST_ANALYZERS=1
#   go-vet, staticcheck, golangci-lint — WITH_GO_ANALYZERS=1
#
# CGO_ENABLED=1 is required: the tree-sitter grammars are C. A
# CGO_ENABLED=0 build cannot work.

# syntax=docker/dockerfile:1

FROM golang:1.26 AS builder

ARG VERSION=0.1.0-dev
ARG COMMIT=unknown

ENV CGO_ENABLED=1
RUN apt-get update \
    && apt-get install -y --no-install-recommends build-essential \
    && rm -rf /var/lib/apt/lists/*

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN go build \
    -ldflags "-X gitlab.local/tools/codereview/internal/version.Version=${VERSION} -X gitlab.local/tools/codereview/internal/version.Commit=${COMMIT}" \
    -o /out/crev ./cmd/crev

# Optional Go toolchain + analyzers. When WITH_GO_ANALYZERS=0 this stage
# copies an empty prefix so the default runtime image does not contain Go.
FROM builder AS go-analyzers
ARG WITH_GO_ANALYZERS=0
RUN mkdir -p /opt/go-analyzers/bin \
    && if [ "$WITH_GO_ANALYZERS" = "1" ]; then \
        GOBIN=/opt/go-analyzers/bin go install honnef.co/go/tools/cmd/staticcheck@latest \
        && curl -sSfL https://raw.githubusercontent.com/golangci/golangci-lint/HEAD/install.sh \
            | sh -s -- -b /opt/go-analyzers/bin latest \
        && cp -a /usr/local/go /opt/go-analyzers/go ; \
    fi

FROM debian:stable-slim

ARG WITH_RUST_ANALYZERS=0

# clang-tidy / clang-format / cppcheck / git / ca-certificates / python3-pip:
# the analyzers this image can reasonably package. Go and Rust toolchains
# stay behind build-args so the default image does not double in size.
RUN apt-get update \
    && apt-get install -y --no-install-recommends \
        ca-certificates \
        git \
        clang-tidy \
        clang-format \
        cppcheck \
        python3 \
        python3-pip \
        curl \
    && rm -rf /var/lib/apt/lists/*

# Debian stable-slim's Python is an externally-managed environment (PEP 668).
# pip install without --break-system-packages fails on this base. These
# packages live only in this image.
RUN python3 -m pip install --no-cache-dir --break-system-packages ruff mypy semgrep

COPY --from=go-analyzers /opt/go-analyzers /opt/go-analyzers
ENV PATH="/opt/go-analyzers/bin:/opt/go-analyzers/go/bin:/usr/local/bin:${PATH}"

RUN if [ "$WITH_RUST_ANALYZERS" = "1" ]; then \
        export CARGO_HOME=/usr/local/cargo RUSTUP_HOME=/usr/local/rustup \
        && curl --proto '=https' --tlsv1.2 -sSf https://sh.rustup.rs \
            | sh -s -- -y --no-modify-path --default-toolchain stable --profile minimal \
                --component clippy --component rustfmt \
        && chmod -R a+rX /usr/local/cargo /usr/local/rustup ; \
    fi
ENV PATH="/usr/local/cargo/bin:${PATH}"

RUN useradd --create-home --home-dir /work --uid 1000 --shell /usr/sbin/nologin crev \
    && mkdir -p /work/configs /work/.crev \
    && chown -R crev:crev /work

COPY --from=builder /out/crev /usr/local/bin/crev
COPY configs/crev.yaml /work/configs/crev.yaml
RUN chown crev:crev /work/configs/crev.yaml

WORKDIR /work
USER crev

# Default --config is configs/crev.yaml, relative to WORKDIR.
# Store default: .crev/state.db. Artifacts default: cwd (.).
ENTRYPOINT ["/usr/local/bin/crev"]
