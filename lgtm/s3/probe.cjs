// Synthetic requests through the normal collector and the stable query endpoints.
const [action, id, millis] = process.argv.slice(2);
const loki = 'http://loki:3100';
const tempo = 'http://tempo:3200';
const collector = 'http://otel-collector:4318';
const now = Number(millis);
const ns = ts => String(BigInt(ts) * 1000000n);
const marker = 'dual-s3-' + id;
const start = ns(now - 1000);

async function request(url, method = 'GET', payload) {
  const result = await fetch(url, {
    method, signal: AbortSignal.timeout(25000),
    headers: {'content-type':'application/json'},
    body: payload && JSON.stringify(payload)
  });
  const body = await result.text();
  if (!result.ok) throw Error(url + ' HTTP ' + result.status + ' ' + body.slice(0, 300));
  return body;
}

async function main() {
  if (action === 'write') {
    const resource = {attributes: [{key:'service.name', value:{stringValue:'dual-s3-check'}}]};
    const spanId = id.slice(0,16);
    const logs = await request(collector + '/v1/logs', 'POST', {
      resourceLogs: [{resource, scopeLogs: [{scope:{name:'dual-s3'}, logRecords:[{
        timeUnixNano:start, traceId:id, spanId, body:{stringValue:marker}
      }]}]}]
    });
    if (Number(JSON.parse(logs || '{}').partialSuccess?.rejectedLogRecords)) throw Error(logs);
    const traces = await request(collector + '/v1/traces', 'POST', {
      resourceSpans: [{resource, scopeSpans: [{scope:{name:'dual-s3'},spans:[{
        traceId:id, spanId, name:marker, kind:2, startTimeUnixNano:start, endTimeUnixNano:ns(now)
      }]}]}]
    });
    if (Number(JSON.parse(traces || '{}').partialSuccess?.rejectedSpans)) throw Error(traces);
    console.log('Collector accepted OTLP logs and traces', id);
  } else if (action === 'read') {
    const params = new URLSearchParams({
      query:'{service_name="dual-s3-check"} |= "' + marker + '"', start:ns(now-60000), end:ns(now+60000)
    });
    await Promise.all([
      request(loki + '/loki/api/v1/query_range?' + params).then(body => {
        const streams = JSON.parse(body).data.result;
        if (!streams.some(s => s.values.some(([ts,line]) => ts === start && line === marker)))
          throw Error('Loki marker missing');
        console.log('Loki LogQL OK', marker);
      }),
      request(tempo + '/api/traces/' + id).then(body => {
        if (!body.includes(marker)) throw Error('Tempo span missing');
        console.log('Tempo trace ID OK', id);
      })
    ]);
  } else throw Error('unknown action');
}
main().catch(e => {console.error(e.message, e.cause || '');process.exitCode = 1});
