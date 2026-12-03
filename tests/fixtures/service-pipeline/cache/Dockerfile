FROM docker.io/library/busybox:1.37.0@sha256:a7dbc319b1438115a207e11930dc4bb3e643dcb3ec0bdd694bb36cd8fad289ec AS build
COPY input.txt /input.txt
RUN sha256sum /input.txt | cut -d ' ' -f 1 > /derived.txt
RUN od -An -N16 -tx1 /dev/urandom > /random.txt

FROM scratch
COPY --from=build /derived.txt /random.txt /
