FROM golang:1.27.5 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /out/kei-kun ./cmd/kei-kun

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/kei-kun /kei-kun
USER nonroot:nonroot
ENTRYPOINT ["/kei-kun"]
