# The dashboard SPA (ADR 0006 §12). Node's version is web/.node-version's; CI checks they match.
FROM node:26.14.0-trixie-slim AS web
WORKDIR /src/web
COPY web/package.json web/pnpm-lock.yaml web/pnpm-workspace.yaml ./
# pnpm at the version package.json's packageManager names, without install scripts.
RUN npm install --global --ignore-scripts "$(node -p "require('./package.json').packageManager")" \
	&& pnpm install --frozen-lockfile
COPY web/ ./
RUN pnpm exec vite build --outDir /out --emptyOutDir

# Only what the binary is built from, so a web/ edit leaves these layers cached.
FROM golang:1.27.5 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/ cmd/
COPY internal/ internal/
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /out/kei-kun ./cmd/kei-kun

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/kei-kun /kei-kun
COPY --from=web /out /web
USER nonroot:nonroot
ENTRYPOINT ["/kei-kun"]
