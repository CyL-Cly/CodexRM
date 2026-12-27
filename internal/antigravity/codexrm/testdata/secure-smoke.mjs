import assert from 'node:assert/strict';
import { parsePairingCode, verifyPairing, connectSecure } from './secure-relay.js';
const { url, code, real } = options;
const endpoint = url.replace('http', 'ws') + '/api/v1/client/ws';
const invite = parsePairingCode(code);
const claim = () => fetch(url + '/api/v2/client/route', {
  method: 'POST', headers: { 'Content-Type': 'application/json' },
  body: JSON.stringify({ route: invite.route }),
});
const response = await claim();
assert.equal(response.status, 200);
const credentials = await response.json();
const key = await verifyPairing(endpoint, credentials, invite);
assert.equal((await claim()).status, 409);
const ws = new WebSocket(endpoint, ['codexrm', 'codexrm.token.' + credentials.token]);
const watchdog = setTimeout(() => { console.error('secure RPC timed out'); process.exit(1); }, 65000);
let ready, fail;
const connected = new Promise((resolve, reject) => { ready = resolve; fail = reject; });
const pending = new Map(), events = [];
let eventReady;
let id = 0;
const secure = connectSecure(ws, credentials.clientId, key, {
  onReady: ready,
  onMessage({ message }) {
    if (message.id && pending.has(message.id)) {
      pending.get(message.id)(message); pending.delete(message.id);
    } else if (message.method) {
      events.push(message); eventReady?.();
    }
  },
  onFailure: fail,
});
ws.onmessage = event => secure.consume(JSON.parse(event.data));
const rpc = (method, params = {}) => new Promise((resolve, reject) => {
  const seq = ++id;
  pending.set(seq, reply => {
    if (reply.error) reject(new Error(`${method}: ${reply.error.message}`));
    else resolve(reply.result);
  });
  if (!secure.send({ type: 'client_message', message: { id: seq, method, params } })) reject(new Error('send failed'));
});
async function completed(turnId) {
  while (true) {
    const e = events.find(event => event.method === 'turn/completed' && event.params.turn.id === turnId);
    if (e) return e.params.turn;
    await new Promise(resolve => { eventReady = resolve; });
  }
}
try {
  await connected;
  const info = await rpc('codexrm/info');
  assert.equal(info.name, 'Antigravity');
  assert.equal(info.mock, false);
  assert.equal(info.computerFiles, false);
  if (!real) {
    assert.equal(info.workspaceTokenUsage, true);
    const usageBefore = await rpc('codexrm/workspace/tokenUsage', { paths: [info.cwd, '/other'] });
    assert.deepEqual(usageBefore[info.cwd], { totalTokens: 1545, archivedTokens: 0 });
    assert.deepEqual(usageBefore['/other'], { totalTokens: 0, archivedTokens: 0 });
    const models = (await rpc('codexrm/model/list')).providers[0].models;
    assert.deepEqual(models.map(model => model.id), ['neon', 'carbon']);
    assert(models[1].supportedReasoningEfforts.some(item => item.reasoningEffort === 'max'));
    const quota = rpc('agy/quota/read');
    const history = (await rpc('thread/list')).data.find(t => t.name === 'Stored ACP session');
    assert.equal((await quota).groups[0].buckets[0].remaining, 0.65);
    assert(history, 'saved ACP session missing before creating a chat');
    const saved = await rpc('codexrm/thread/snapshot', { threadId: history.id });
    assert.equal(saved.thread.turns[0].items[1].text, 'original response');
    const { turn } = await rpc('turn/start', { threadId: history.id, input: [{ type: 'text', text: 'continue' }] });
    assert.equal((await completed(turn.id)).status, 'completed');
  }
  const { thread } = await rpc('thread/start', { cwd: info.cwd, model: real ? 'antigravity' : 'carbon', ...(real ? {} : { reasoningEffort: 'max' }) });
  if (!real) {
    assert.equal(thread.model, 'carbon');
    assert.equal(thread.codexrmReasoningEffort, 'max');
  }
  assert((await rpc('thread/list')).data.some(t => t.id === thread.id));
  const { turn } = await rpc('turn/start', { threadId: thread.id, input: [{ type: 'text', text: 'Reply with the exact word OREGON.' }] });
  const first = await completed(turn.id);
  assert.equal(first.status, 'completed');
  assert(first.items.some(item => item.type === 'agentMessage' && item.text.includes('OREGON')));
  assert(events.some(event => event.method === 'item/agentMessage/delta' && event.params.turnId === turn.id));
  const modelChange = real ? {} : { collaborationMode: { mode: 'default', settings: { model: 'neon', reasoning_effort: 'xhigh' } } };
  const next = await rpc('turn/start', { threadId: thread.id, ...modelChange, input: [{ type: 'text', text: 'What was that exact word? Repeat it.' }] });
  const second = await completed(next.turn.id);
  assert.equal(second.status, 'completed');
  if (real) assert(second.items.some(item => item.type === 'agentMessage' && item.text.includes('OREGON')));
  const read = await rpc('codexrm/thread/snapshot', { threadId: thread.id });
  assert.equal(read.thread.turns.length, 2);
  if (!real) {
    assert.equal(read.thread.model, 'neon');
    assert.equal(read.thread.codexrmReasoningEffort, 'xhigh');
    assert.equal(info.threadFork, true);
    assert.equal(info.threadDelete, true);
    const branch = (await rpc('thread/fork', {threadId:thread.id, excludeTurns:true})).thread;
    assert.notEqual(branch.id,thread.id);
    assert.equal(branch.forkedFromId,thread.id);
    assert.equal(branch.codexrmReasoningEffort,'xhigh');
    assert.equal(branch.turns,undefined);
    const target = {threadId:branch.id};
    assert.equal((await rpc('thread/resume',target)).thread.historyMode,'paginated');
    const branchRead = await rpc('codexrm/thread/snapshot',target);
    assert.equal(branchRead.thread.turns.length,2);
    assert.notEqual(branchRead.thread.turns[0].id,read.thread.turns[0].id);
    const reply = await rpc('turn/start',{...target,input:[{type:'text',text:'branch only'}]});
    assert.equal((await completed(reply.turn.id)).status,'completed');
    assert.equal((await rpc('codexrm/thread/snapshot',{threadId:thread.id})).thread.turns.length,2);
    await rpc('codexrm/thread/pin',{...target,pinned:true});
    await rpc('thread/archive',target);
    assert.equal((await rpc('codexrm/thread/related',target)).data.length,2);
    await rpc('thread/delete',target);
    assert(!(await rpc('codexrm/thread/pins')).ids.includes(branch.id));
    assert.equal((await rpc('codexrm/thread/related',{threadId:thread.id})).data.length,1);
    assert(events.some(e => e.method==='thread/deleted' && e.params.threadId===branch.id));
    await assert.rejects(rpc('thread/read',target), /not found/);
    await assert.rejects(rpc('turn/start', { threadId: thread.id, model: 'bogus', input: [{ type: 'text', text: 'reject' }] }), /model is no longer available/);
    const slow = await rpc('turn/start', { threadId: thread.id, input: [{ type: 'text', text: 'interrupt' }] });
    await assert.rejects(rpc('thread/delete',{threadId:thread.id}));
    await assert.rejects(rpc('thread/fork',{threadId:thread.id}), /active/);
    await rpc('turn/interrupt', { threadId: thread.id, turnId: slow.turn.id });
    assert.equal((await completed(slow.turn.id)).status, 'interrupted');
    await assert.rejects(rpc('turn/start', { threadId: thread.id, input: [{ type: 'image' }] }), /only text and uploaded/);
    assert.equal(info.attachments.relayImages, true);
    const png = 'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAIAAACQd1PeAAAADElEQVR4nGP4z8AAAAMBAQDJ/pLvAAAAAElFTkSuQmCC';
    const bytes = Buffer.from(png, 'base64');
    const prefix = 'codexrm/chatImage/';
    const { id: fileId } = await rpc(prefix + 'begin', { name: 'pixel.png', size: bytes.length });
    await assert.rejects(rpc(prefix + 'finish', { id: fileId }));
    for (const [start, end] of [[0, 16], [16, bytes.length]]) {
      const chunk = await rpc(prefix + 'chunk', { id: fileId, offset: start, data: bytes.subarray(start, end).toString('base64') });
      assert.equal(chunk.offset, end);
    }
    const file = await rpc(prefix + 'finish', { id: fileId });
    const uploaded = await rpc(prefix + 'read', { id: file.id, offset: 0 });
    assert.equal(uploaded.data, png);
    const marker = { type: 'text', text: '[CodexRM attachment] ' + JSON.stringify(file), text_elements: [] };
    const ref = { type: 'localImage', path: file.path };
    const imageTurn = await rpc('turn/start', { threadId: thread.id, input: [{ type: 'text', text: 'describe this' }, marker, ref] });
    const imageResult = await completed(imageTurn.turn.id);
    assert.equal(imageResult.status, 'completed');
    assert.equal(imageResult.items[1].text, `ACP: describe this [image/png:${png}]`);
    assert.deepEqual(imageResult.items[0].content.at(-1), ref);
    assert.deepEqual(JSON.parse(imageResult.items[0].content[1].text.slice('[CodexRM attachment] '.length)), file);
    const imageOnly = await rpc('turn/start', { threadId: thread.id, input: [marker, ref] });
    assert.equal((await completed(imageOnly.turn.id)).items[1].text, `ACP:  [image/png:${png}]`);
    const reloaded = await rpc('codexrm/thread/snapshot', { threadId: thread.id });
    assert.deepEqual(reloaded.thread.turns.find(t => t.id === imageTurn.turn.id).items[0].content.at(-1), ref);
  }
  await rpc('thread/name/set', { threadId: thread.id, name: 'ACP smoke' });
  await rpc('thread/archive', { threadId: thread.id });
  assert.equal((await rpc('thread/list', { archived: true })).data[0].name, 'ACP smoke');
  if (!real) {
    await rpc('thread/archive', { threadId: (await rpc('thread/list')).data.find(t => t.name === 'Stored ACP session').id });
    const usageAfter = await rpc('codexrm/workspace/tokenUsage', { paths: [info.cwd] });
    assert.deepEqual(usageAfter[info.cwd], { totalTokens: 1545, archivedTokens: 1200 });
  }
} finally {
  clearTimeout(watchdog);
  ws.close();
}
