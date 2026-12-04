FROM scratch
COPY pilot-dispatch /pilot-dispatch
COPY catalog.json /catalog.json
USER 65532:65532
EXPOSE 8765
CMD ["/pilot-dispatch", "serve"]
