// Pulp's browser execution root. It hosts capability-free WASI reactor cells
// directly in WebAssembly and exposes the same opaque provider-call boundary
// as the native host. Capability adapters are explicit imports layered on top.

const ERRNO_SUCCESS = 0;
const ERRNO_BADF = 8;
const ERRNO_NOSYS = 52;

function u8(memory) { return new Uint8Array(memory.buffer); }
function view(memory) { return new DataView(memory.buffer); }

export class BrowserWASI {
  constructor({ stdout = console.log, stderr = console.error, random = globalThis.crypto } = {}) {
    this.instance = null;
    this.stdout = stdout;
    this.stderr = stderr;
    this.random = random;
  }

  bind(instance) { this.instance = instance; }
  memory() {
    const memory = this.instance?.exports?.memory;
    if (!(memory instanceof WebAssembly.Memory)) throw new Error('Pulp browser cell exports no memory');
    return memory;
  }

  imports() {
    const self = this;
    return {
      sched_yield: () => ERRNO_SUCCESS,
      proc_exit: (code) => { throw new Error(`Pulp browser cell exited (${code})`); },
      args_sizes_get: (argc, size) => { const d = view(self.memory()); d.setUint32(argc, 0, true); d.setUint32(size, 0, true); return 0; },
      args_get: () => ERRNO_SUCCESS,
      environ_sizes_get: (count, size) => { const d = view(self.memory()); d.setUint32(count, 0, true); d.setUint32(size, 0, true); return 0; },
      environ_get: () => ERRNO_SUCCESS,
      clock_time_get: (_id, _precision, result) => {
        const nanos = BigInt(Date.now()) * 1000000n;
        view(self.memory()).setBigUint64(result, nanos, true);
        return ERRNO_SUCCESS;
      },
      random_get: (ptr, len) => {
        if (!self.random?.getRandomValues) return ERRNO_NOSYS;
        const target = u8(self.memory()).subarray(ptr, ptr + len);
        for (let offset = 0; offset < target.length; offset += 65536) self.random.getRandomValues(target.subarray(offset, offset + 65536));
        return ERRNO_SUCCESS;
      },
      fd_write: (fd, iovs, count, written) => {
        const memory = self.memory(), d = view(memory), chunks = [];
        let total = 0;
        for (let i = 0; i < count; i++) {
          const ptr = d.getUint32(iovs + i * 8, true), len = d.getUint32(iovs + i * 8 + 4, true);
          chunks.push(u8(memory).slice(ptr, ptr + len)); total += len;
        }
        d.setUint32(written, total, true);
        const bytes = new Uint8Array(total); let at = 0;
        for (const chunk of chunks) { bytes.set(chunk, at); at += chunk.length; }
        (fd === 2 ? self.stderr : self.stdout)(new TextDecoder().decode(bytes).replace(/\n$/, ''));
        return ERRNO_SUCCESS;
      },
      fd_read: (_fd, _iovs, _count, read) => { view(self.memory()).setUint32(read, 0, true); return ERRNO_SUCCESS; },
      fd_close: () => ERRNO_SUCCESS,
      fd_fdstat_get: (fd, stat) => {
        if (fd > 2) return ERRNO_BADF;
        u8(self.memory()).fill(0, stat, stat + 24);
        u8(self.memory())[stat] = 2; // character device
        return ERRNO_SUCCESS;
      },
      fd_fdstat_set_flags: () => ERRNO_SUCCESS,
      fd_prestat_get: () => ERRNO_BADF,
      fd_prestat_dir_name: () => ERRNO_BADF,
      poll_oneoff: () => ERRNO_NOSYS,
    };
  }
}

function mergeImports(base, additions = {}) {
  const merged = {};
  for (const [module, values] of Object.entries(base)) merged[module] = { ...values };
  for (const [module, values] of Object.entries(additions)) merged[module] = { ...(merged[module] || {}), ...values };
  return merged;
}

export class BrowserCell {
  constructor(instance, wasi) { this.instance = instance; this.wasi = wasi; }
  get exports() { return this.instance.exports; }
  get memory() { return this.exports.memory; }

  static async instantiate(source, { imports = {}, config = new Uint8Array(), wasi = new BrowserWASI() } = {}) {
    const bytes = source instanceof Response ? await source.arrayBuffer() : source;
    const module = await WebAssembly.compile(bytes);
    const instance = await WebAssembly.instantiate(module, mergeImports({ wasi_snapshot_preview1: wasi.imports() }, imports));
    wasi.bind(instance);
    instance.exports._initialize?.();
    const cell = new BrowserCell(instance, wasi);
    cell.initialize(config);
    return cell;
  }

  static async fetch(url, options) {
    const response = await globalThis.fetch(url);
    if (!response.ok) throw new Error(`fetch Pulp browser cell: ${response.status}`);
    return BrowserCell.instantiate(response, options);
  }

  allocate(bytes) {
    if (!bytes?.length) return 0;
    const ptr = this.exports.pulp_alloc(bytes.length);
    if (!ptr) throw new Error('Pulp browser cell allocation failed');
    u8(this.memory).set(bytes, ptr);
    return ptr;
  }

  initialize(config = new Uint8Array()) {
    const ptr = this.allocate(config);
    try {
      const code = this.exports.pulp_init(ptr, config.length);
      if (code !== 0) throw new Error(`Pulp browser cell initialization failed (${code})`);
    } finally { if (ptr) this.exports.pulp_free(ptr, config.length); }
  }

  call(provider, args = new Uint8Array()) {
    const name = new TextEncoder().encode(provider), namePtr = this.allocate(name), argsPtr = this.allocate(args);
    const out = this.exports.pulp_alloc(8);
    if (!out) throw new Error('Pulp browser call allocation failed');
    try {
      const code = this.exports.pulp_on_call(namePtr, name.length, argsPtr, args.length, out, out + 4);
      if (code !== 0) throw new Error(`Pulp browser provider ${provider} failed (${code})`);
      const d = view(this.memory), ptr = d.getUint32(out, true), len = d.getUint32(out + 4, true);
      const result = len ? u8(this.memory).slice(ptr, ptr + len) : new Uint8Array();
      if (ptr) this.exports.pulp_free(ptr, len);
      return result;
    } finally {
      this.exports.pulp_free(out, 8);
      if (argsPtr) this.exports.pulp_free(argsPtr, args.length);
      if (namePtr) this.exports.pulp_free(namePtr, name.length);
    }
  }

  shutdown() { return this.exports.pulp_shutdown?.() ?? 0; }
}

export class BrowserWorkerCell {
  constructor(worker, timeoutMS) {
    this.worker = worker;
    this.timeoutMS = timeoutMS;
    this.nextID = 1;
    this.pending = new Map();
    worker.onmessage = event => this.complete(event.data);
    worker.onerror = event => this.fail(new Error(event.message || 'Pulp browser worker failed'));
  }

  static async instantiateGroup(declarations, { workerURL = './pulp/worker.mjs', timeoutMS = 5000 } = {}) {
    const worker = new Worker(workerURL, { type: 'module', name: 'pulp-cell' });
    const cell = new BrowserWorkerCell(worker, timeoutMS > 0 ? timeoutMS : 5000);
    const transfers = [];
    const cells = declarations.map(declared => {
      const artifact = declared.artifact instanceof Uint8Array ? declared.artifact.slice() : new Uint8Array(declared.artifact);
      transfers.push(artifact.buffer);
      return { ...declared, artifact: artifact.buffer };
    });
    await cell.request('initialize', { cells }, transfers);
    return cell;
  }

  request(operation, payload = {}, transfers = []) {
    const id = this.nextID++;
    return new Promise((resolve, reject) => {
      const timeout = setTimeout(() => {
        this.pending.delete(id);
        this.worker.terminate();
        const error = new Error(`Pulp browser cell ${operation} timed out after ${this.timeoutMS}ms`);
        reject(error);
        this.fail(error);
      }, this.timeoutMS);
      this.pending.set(id, { resolve, reject, timeout });
      this.worker.postMessage({ id, operation, ...payload }, transfers);
    });
  }

  complete(message) {
    const pending = this.pending.get(message?.id);
    if (!pending) return;
    this.pending.delete(message.id);
    clearTimeout(pending.timeout);
    if (!message.ok) pending.reject(new Error(message.error || 'Pulp browser worker operation failed'));
    else pending.resolve(message);
  }

  fail(error) {
    for (const pending of this.pending.values()) {
      clearTimeout(pending.timeout);
      pending.reject(error);
    }
    this.pending.clear();
  }

  async callCell(cell, provider, args = new Uint8Array()) {
    const body = args instanceof Uint8Array ? args.slice() : new Uint8Array(args);
    const response = await this.request('call', { cell, provider, args: body.buffer }, [body.buffer]);
    return new Uint8Array(response.result || new ArrayBuffer(0));
  }

  async shutdown() {
    try {
      const response = await this.request('shutdown');
      return response.code ?? 0;
    } finally {
      this.worker.terminate();
    }
  }
}

export class BrowserProduct {
  constructor(manifest, cells) { this.manifest = manifest; this.cells = cells; }

  static async fetch(manifestURL = './pulp/pulp.browser.json') {
    const response = await globalThis.fetch(manifestURL);
    if (!response.ok) throw new Error(`fetch Pulp browser manifest: ${response.status}`);
    const manifest = await response.json();
    if (manifest.schema !== 'pulp.browser-product/v1' || !Array.isArray(manifest.cells)) {
      throw new Error('invalid Pulp browser product manifest');
    }
    const base = new URL(manifestURL, globalThis.location?.href || 'http://localhost/');
    const surface = new URL('../', base);
    const cells = new Map(), groups = new Map();
    for (const declared of manifest.cells) {
      if (!declared.id || cells.has(declared.id) || !declared.asset || !/^[a-f0-9]{64}$/.test(declared.sha256 || '')) {
        throw new Error('invalid Pulp browser cell declaration');
      }
      const artifact = await globalThis.fetch(new URL(declared.asset, surface));
      if (!artifact.ok) throw new Error(`fetch Pulp browser cell ${declared.id}: ${artifact.status}`);
      const bytes = new Uint8Array(await artifact.arrayBuffer());
      const actual = [...new Uint8Array(await globalThis.crypto.subtle.digest('SHA-256', bytes))]
        .map(value => value.toString(16).padStart(2, '0')).join('');
      if (actual !== declared.sha256) throw new Error(`Pulp browser cell ${declared.id} SHA-256 mismatch`);
      const timeoutMS = declared.call_timeout_ms > 0 ? declared.call_timeout_ms : 5000;
      const group = declared.group || declared.id;
      if (!groups.has(group)) groups.set(group, []);
      groups.get(group).push({ ...declared, artifact: bytes });
    }
    for (const declarations of groups.values()) {
      if (typeof Worker === 'function') {
        const timeoutMS = Math.max(...declarations.map(value => value.call_timeout_ms > 0 ? value.call_timeout_ms : 5000));
        const worker = await BrowserWorkerCell.instantiateGroup(declarations, { workerURL: new URL('worker.mjs', base), timeoutMS });
        for (const declared of declarations) cells.set(declared.id, { call: (provider, args) => worker.callCell(declared.id, provider, args), shutdown: () => worker.shutdown() });
      } else {
        for (const declared of declarations) cells.set(declared.id, await BrowserCell.instantiate(declared.artifact));
      }
    }
    return new BrowserProduct(manifest, cells);
  }

  cell(id) {
    const cell = this.cells.get(id);
    if (!cell) throw new Error(`Pulp browser product has no cell ${id}`);
    return cell;
  }
}
