FROM golang:1.21-bullseye AS builder

RUN mkdir /app
WORKDIR /app
COPY . .
RUN go mod download
RUN go build -o bin/redblue ./cmd/redblue

FROM ubuntu:focal

RUN mkdir /redblue
WORKDIR /redblue
COPY --from=builder /app/bin/redblue /redblue/redblue

ENTRYPOINT ["/redblue/redblue"]
CMD ["all"]
