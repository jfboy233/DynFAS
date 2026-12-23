FROM golang:1.26 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/ cmd/
COPY internal/ internal/
RUN CGO_ENABLED=0 go build -trimpath -o /dynfas ./cmd/dynfas
FROM scratch
COPY --from=build /dynfas /dynfas
ENTRYPOINT ["/dynfas"]
