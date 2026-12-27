FROM golang:1.27 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
# The version reports the commit that was built: pass VERSION, for example
# --build-arg VERSION=$(git describe --always --dirty).
ARG VERSION=0.1.0
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X github.com/itzmetanjim/merganser/internal/brand.Version=${VERSION}" -o /out/ ./cmd/...

# Debian with git, curl and certificates in it.
FROM buildpack-deps:stable-scm
RUN useradd --system --uid 10000 --home-dir /var/lib/merganser --create-home merganser
COPY --from=build /out/ /usr/local/bin/
USER merganser
ENV FORGE_INSTANCE__DATA=/var/lib/merganser
VOLUME /var/lib/merganser
EXPOSE 3000 2222
HEALTHCHECK CMD curl -fsS http://127.0.0.1:3000/healthz || exit 1
CMD ["merganser", "serve"]
