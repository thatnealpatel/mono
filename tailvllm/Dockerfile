FROM golang:1.27.5-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY main.go memfd.go download.py ./
RUN CGO_ENABLED=0 go build -trimpath -o /tailvllm .

FROM vllm/vllm-openai:v0.35.0
COPY --from=build /tailvllm /usr/local/bin/tailvllm
ENTRYPOINT ["/usr/local/bin/tailvllm"]
