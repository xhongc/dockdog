FROM --platform=$BUILDPLATFORM node:22-alpine AS frontend
WORKDIR /src
COPY package.json package-lock.json ./
RUN npm ci
COPY frontend ./frontend
RUN npm run build

FROM --platform=$BUILDPLATFORM golang:1.23-alpine AS build
ARG TARGETOS
ARG TARGETARCH
WORKDIR /src
COPY go.mod go.sum main.go store.go updater.go registry.go resource_ops.go admin.go backup.go ai.go agent.go agent_api.go agent_tools.go compose_deploy.go deployment_docs.go launcher.go ./
COPY internal ./internal
COPY --from=frontend /src/web ./web
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags='-s -w' -o /dockdog .

FROM alpine:3.22 AS pigo
ARG TARGETARCH
RUN apk add --no-cache curl
RUN arch="$TARGETARCH"; if [ "$arch" = amd64 ]; then arch=x86_64; fi; \
    file="pigo_0.5.6_Linux_${arch}.tar.gz"; \
    curl -fsSL "https://github.com/smallnest/pigo/releases/download/v0.5.6/$file" -o "/tmp/$file" && \
    curl -fsSL "https://github.com/smallnest/pigo/releases/download/v0.5.6/checksums.txt" -o /tmp/checksums.txt && \
    cd /tmp && grep "  $file\$" checksums.txt | sha256sum -c - && tar -xzf "$file" pigo

FROM docker:27-cli
COPY --from=build /dockdog /dockdog
COPY --from=pigo /tmp/pigo /usr/local/bin/pigo
EXPOSE 8080
ENTRYPOINT ["/dockdog"]
