const http = require("node:http");

const upstreams = {};
const target = http.createServer((req, res) => {
  const resource = new URL(req.url, "http://fixture.invalid").pathname;
  upstreams[resource] = (upstreams[resource] ?? 0) + 1;
  const cls = req.headers["x-jul-client-class"] ?? "";
  if (resource === "/catalog") {
    res.writeHead(200, { "content-type": "text/plain", "cache-control": "public, max-age=60" });
    res.end("catalog\n");
    return;
  }
  const delay = resource === "/account" ? 5 : resource === "/read" ? 3 : 0;
  setTimeout(() => {
    res.writeHead(200, { "content-type": "text/plain", "cache-control": "private, no-store" });
    res.end(resource + "|" + cls + "\n");
  }, delay);
});
target.listen(0, "127.0.0.1", () => process.send({ port: target.address().port }));
process.on("message", request => {
  if (request.type === "count") process.send({ count: upstreams[request.resource] ?? 0 });
});
process.once("disconnect", () => target.close());
