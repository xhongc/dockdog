FROM node:22-alpine AS frontend
WORKDIR /src
COPY package.json package-lock.json ./
RUN npm ci
COPY frontend ./frontend
RUN npm run build

FROM golang:1.23-alpine AS build
WORKDIR /src
COPY go.mod main.go ./
COPY --from=frontend /src/web ./web
RUN CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o /dockdog .

FROM docker:27-cli
COPY --from=build /dockdog /dockdog
EXPOSE 8080
ENTRYPOINT ["/dockdog"]
