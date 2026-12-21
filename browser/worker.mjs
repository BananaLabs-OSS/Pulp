import { BrowserCell, BrowserWASI } from './runtime.mjs';

const cells = new Map();
const declarations = new Map();
const bytes = (memory, ptr, len) => new Uint8Array(memory.buffer).slice(ptr, ptr + len);
const text = (memory, ptr, len) => new TextDecoder().decode(bytes(memory, ptr, len));

function siblingImports(callerID, wasi) {
  return { pulp: {
    pulp_app_call_v1() { return 99; },
    pulp_call(targetPtr, targetLen, namePtr, nameLen, argsPtr, argsLen, responsePtr, responseLen) {
    try {
      const memory = wasi.memory();
      const targetName = text(memory, targetPtr, targetLen);
      const provider = text(memory, namePtr, nameLen);
      const caller = declarations.get(callerID);
      const pair = [...declarations].find(([id, value]) => id === targetName || value.name === targetName);
      const target = pair && cells.get(pair[0]);
      const targetDeclaration = pair && pair[1];
      if (!target || !caller.consumes.includes(provider) || !targetDeclaration.provides.includes(provider)) return 11;
      const result = target.call(provider, bytes(memory, argsPtr, argsLen));
      let pointer = 0;
      if (result.length) {
        pointer = wasi.instance.exports.pulp_alloc(result.length);
        if (!pointer) return 7;
        new Uint8Array(memory.buffer).set(result, pointer);
      }
      const view = new DataView(memory.buffer);
      view.setUint32(responsePtr, pointer, true);
      view.setUint32(responseLen, result.length, true);
      return 0;
    } catch (_) { return 99; }
    }
  } };
}

async function initializeGroup(group) {
  for (const declared of group) declarations.set(declared.id, declared);
  for (const declared of group) {
    const wasi = new BrowserWASI();
    const config = declared.config ? Uint8Array.from(atob(declared.config), character => character.charCodeAt(0)) : new Uint8Array();
    const cell = await BrowserCell.instantiate(declared.artifact, { wasi, config, imports: siblingImports(declared.id, wasi) });
    cells.set(declared.id, cell);
  }
}

self.onmessage = async event => {
  const { id, operation } = event.data || {};
  try {
    if (operation === 'initialize') await initializeGroup(event.data.cells);
    else if (operation === 'call') {
      const cell = cells.get(event.data.cell);
      if (!cell) throw new Error(`unknown Pulp browser cell ${event.data.cell}`);
      const result = cell.call(event.data.provider, new Uint8Array(event.data.args || new ArrayBuffer(0)));
      self.postMessage({ id, ok: true, result: result.buffer }, [result.buffer]);
      return;
    } else if (operation === 'shutdown') {
      for (const cell of [...cells.values()].reverse()) cell.shutdown();
      self.postMessage({ id, ok: true, code: 0 });
      self.close();
      return;
    } else throw new Error(`unsupported Pulp browser worker operation ${operation}`);
    self.postMessage({ id, ok: true });
  } catch (error) {
    self.postMessage({ id, ok: false, error: error instanceof Error ? error.message : String(error) });
  }
};
