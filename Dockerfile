# syntax=docker/dockerfile:1.7
FROM golang:1.27.4-alpine AS build
ARG VERSION=dev
ARG COMMIT=none
ARG TREE_STATE=unknown
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath \
      -ldflags "-s -w -X main.version=${VERSION} -X main.commit=${COMMIT} -X main.tree_state=${TREE_STATE}" \
      -o /out/proxy ./cmd/proxy

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/proxy /proxy
USER nonroot:nonroot
EXPOSE 8080
ENTRYPOINT ["/proxy"]
