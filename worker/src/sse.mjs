import { estimateTokens } from "./plaintext.mjs";
import { resolveUsage, usageLooksUseful } from "./usage.mjs";
import { classifyError } from "./errors.mjs";

const diagnosticModels = new Set(
  String(process.env.QODER_SSE_DIAGNOSTIC_MODELS || "")
    .split(",")
    .map((model) => model.trim().toLowerCase().replace(/[\s_]+/g, "-"))
    .filter(Boolean),
);

function shouldDiagnoseModel(model) {
  const normalized = String(model || "").trim().toLowerCase().replace(/[\s_]+/g, "-");
  return diagnosticModels.has("*") || diagnosticModels.has(normalized);
}

function summarizeSseBody(body) {
  if (!body || typeof body !== "object") return { kind: typeof body };
  const choice = Array.isArray(body.choices) ? body.choices[0] : null;
  const delta = choice?.delta && typeof choice.delta === "object" ? choice.delta : null;
  return {
    keys: Object.keys(body).slice(0, 24),
    choiceKeys: choice ? Object.keys(choice).slice(0, 24) : [],
    deltaKeys: delta ? Object.keys(delta).slice(0, 24) : [],
    choiceCount: Array.isArray(body.choices) ? body.choices.length : 0,
    hasError: Boolean(body.error),
    hasUsage: usageLooksUseful(body),
  };
}

function scoreUpstreamError(err) {
  if (!err || typeof err !== "object") return 0;
  const code = String(err.code || "").toLowerCase();
  const type = String(err.type || "").toLowerCase();
  const msg = String(err.message || err.localizedMessage || "").toLowerCase();
  let score = 1;
  if (code === "insufficient_quota" || type === "insufficient_quota") score += 100;
  if (msg.includes("exceeded your current quota") || msg.includes("token-limit")) score += 90;
  if (code.includes("429") || msg.includes("response code=429") || msg.includes("too many requests")) score += 40;
  if (msg.includes("unknown sse issue")) score -= 50; // generic wrapper, prefer nested quota error
  if (err.message || err.localizedMessage) score += Math.min(20, String(err.message || err.localizedMessage).length / 20);
  return score;
}

function rememberError(prev, next) {
  if (!next) return prev;
  if (!prev) return next;
  return scoreUpstreamError(next) >= scoreUpstreamError(prev) ? next : prev;
}

function formatUpstreamError(err) {
  const nested = err?.data && typeof err.data === "object" ? err.data : {};
  const code = err?.code || err?.type || nested.code || nested.msgCode || "upstream_error";
  const type = err?.type || nested.type || "api_error";
  let msg = err?.message || err?.localizedMessage || err?.msg || nested.message || nested.msg || JSON.stringify(err).slice(0, 300);
  // Aliyun/Qoder often returns insufficient_quota for input token-limit, not zero balance.
  if (/token-limit|oversized prompt|prompt too (large|long)|context length|local precheck rejected/i.test(String(msg))) {
    return {
      code: "prompt_too_large",
      type: "invalid_request_error",
      message: "Upstream model input token limit hit. Reduce system prompt / history / tools. Detail: " + msg,
    };
  }
  if (code === "insufficient_quota" || type === "insufficient_quota" || /exceeded your current quota|额度已用尽|额度用尽|购买加量包/i.test(String(msg))) {
    return {
      code: "insufficient_quota",
      type: "insufficient_quota",
      message:
        "Upstream model quota exhausted. Detail: " + msg,
    };
  }
  if (/unknown sse issue|sse connection failed|response code=429/i.test(String(msg))) {
    msg = `Upstream rate-limited/quota error (429). Original: ${msg}`;
  }
  return { code, type, message: msg };
}


export function parseNestedOpenAIChunks(sseText) {
  // Chunk arrays + a single join avoid O(n^2) string reallocation on long
  // responses and large tool-call argument streams.
  const contentParts = [];
  const reasoningParts = [];
  let error = null;
  const toolCallsByIndex = new Map();
  let finishReason = null;
  let eventName = "message";
  let usageAcc = null;
  for (const line of String(sseText || "").split(/\n/)) {
    if (line.startsWith("event:")) {
      eventName = line.slice(6).trim() || "message";
      continue;
    }
    if (!line.startsWith("data:")) continue;
    const raw = line.slice(5).trim();
    if (!raw || raw === "[DONE]") continue;
    try {
      if (eventName === "error") {
        const errBody = JSON.parse(raw);
        error = rememberError(error, errBody.error || errBody);
        eventName = "message";
        continue;
      }
      const outer = JSON.parse(raw);
      const bodyRaw = outer.body;
      if (bodyRaw === "[DONE]") continue;
      const body = typeof bodyRaw === "string" ? JSON.parse(bodyRaw) : bodyRaw;
      if (usageLooksUseful(outer) || usageLooksUseful(body)) {
        usageAcc = resolveUsage([usageAcc, outer, body], usageAcc || {});
      }
      if (body?.error && !body?.choices) {
        error = rememberError(error, body.error);
      } else if ((body?.code || body?.msgCode) && !body?.choices) {
        error = rememberError(error, body);
      } else {
        const choice = body?.choices?.[0] || {};
        if (choice.finish_reason) finishReason = choice.finish_reason;
        const delta = choice.delta || {};
        if (delta.content) contentParts.push(delta.content);
        if (delta.reasoning_content) reasoningParts.push(delta.reasoning_content);
        else if (delta.reasoning) reasoningParts.push(delta.reasoning);
        const tcs = delta.tool_calls || choice.message?.tool_calls;
        if (Array.isArray(tcs)) {
          for (const tc of tcs) {
            const idx = Number.isInteger(tc.index) ? tc.index : toolCallsByIndex.size;
            const prev = toolCallsByIndex.get(idx) || {
              id: "",
              type: "function",
              function: { name: "", arguments: [] },
            };
            if (tc.id) prev.id = tc.id;
            if (tc.type) prev.type = tc.type;
            if (tc.function?.name) prev.function.name += tc.function.name;
            if (tc.function?.arguments) prev.function.arguments.push(tc.function.arguments);
            toolCallsByIndex.set(idx, prev);
          }
        }
      }
      eventName = "message";
    } catch {
      eventName = "message";
      // ignore malformed event
    }
  }
  const tool_calls = [...toolCallsByIndex.entries()]
    .sort((a, b) => a[0] - b[0])
    .map(([, v]) => ({
      ...v,
      function: v.function
        ? { ...v.function, arguments: Array.isArray(v.function.arguments) ? v.function.arguments.join("") : v.function.arguments }
        : v.function,
    }))
    .filter((v) => v.function?.name);
  return { content: contentParts.join(""), reasoning: reasoningParts.join(""), error, tool_calls, finish_reason: finishReason, usage: usageAcc };
}

export async function readSSEText(res, { maxBytes = 2_000_000 } = {}) {
  const reader = res.body.getReader();
  const decoder = new TextDecoder("utf-8");
  let out = "";
  while (true) {
    const { value, done } = await reader.read();
    if (done) break;
    out += decoder.decode(value, { stream: true });
    if (out.length >= maxBytes) break;
  }
  out += decoder.decode();
  try {
    reader.cancel();
  } catch {}
  return out;
}

function extractDeltaFromOuter(raw) {
  if (raw === "[DONE]") return { done: true };
  const outer = JSON.parse(raw);
  if (outer === "[DONE]") return { done: true };
  if (typeof outer?.body === "string") {
    if (outer.body === "[DONE]" || outer.body === '"[DONE]"') return { done: true };
    const body = JSON.parse(outer.body);
    return { body, statusCode: outer.statusCodeValue || outer.statusCode };
  }
  if (outer?.choices) return { body: outer };
  return { body: outer };
}

function writeStructuredStreamError(res, source) {
  if (!res || res.destroyed || res.writableEnded) return;
  const raw = source && typeof source === "object" ? source : { message: String(source || "upstream stream failed") };
  const message = String(raw.message || raw.localizedMessage || "upstream stream failed");
  const classified = classifyError({
    ...raw,
    error: raw,
    body: JSON.stringify({ error: raw }),
    message,
  });
  const payload = {
    message: classified.message,
    type: raw.type || classified.type,
    code: raw.code != null ? String(raw.code) : classified.code,
    kind: raw.kind || classified.kind,
    status: classified.status,
    failover: classified.failover,
    ...(classified.retryAfterSec > 0 ? { retry_after: classified.retryAfterSec } : {}),
  };
  try {
    res.write(`event: error\ndata: ${JSON.stringify({ error: payload })}\n\n`);
    if (typeof res.flush === "function") res.flush();
  } catch {
  }
}

/**
 * Stream nested Qoder SSE to OpenAI-compatible SSE chunks in realtime.
 * Returns { model, content, reasoning }.
 */
export async function pipeNestedSseToOpenAI(upstreamRes, res, { model = "auto", id, promptTokens = 0, estimatedCompletion = 0 } = {}) {
  const chatId = id || `chatcmpl-${Date.now()}`;
  const created = Math.floor(Date.now() / 1000);
  // Parts arrays join once at the end — avoids O(n^2) string churn while
  // still retaining the full text for usage estimation and diagnostics.
  const contentParts = [];
  const reasoningParts = [];
  let contentLen = 0;
  let reasoningLen = 0;
  let roleSent = false;
  let buffer = "";
  let eventName = "message";
  let sawDone = false;
  let sawError = null;
  let eventCount = 0;
  const toolCallsByIndex = new Map();
  const anonymousToolCallIndices = new Map();
  let nextToolCallIndex = 0;
  let finishReason = null;
  let usageAcc = null;
  const diagnostic = shouldDiagnoseModel(model);
  let frameCount = 0;
  let parseErrorCount = 0;
  let usageSeen = false;
  const eventNames = new Set();
  const frameKinds = new Set();
  const statusCodes = new Set();
  const bodyShapes = [];
  const recordBodyShape = (body) => {
    if (!diagnostic || bodyShapes.length >= 12) return;
    bodyShapes.push(summarizeSseBody(body));
  };
  const emitDiagnostic = (stage) => {
    if (!diagnostic) return;
    console.error("[sse] qoder model diagnostic", JSON.stringify({
      stage,
      model,
      upstreamStatus: upstreamRes.status ?? null,
      eventCount,
      frameCount,
      eventNames: [...eventNames],
      frameKinds: [...frameKinds],
      statusCodes: [...statusCodes],
      bodyShapes,
      sawDone,
      finishReason,
      contentLength: contentLen,
      reasoningLength: reasoningLen,
      toolCallCount: toolCallsByIndex.size,
      parseErrorCount,
      usageSeen,
    }));
  };

  const writeChunk = (delta, finish_reason = null) => {
    res.write(
      `data: ${JSON.stringify({
        id: chatId,
        object: "chat.completion.chunk",
        created,
        model,
        choices: [{ index: 0, delta, finish_reason }],
      })}\n\n`,
    );
    if (typeof res.flush === "function") res.flush();
  };

  const ensureRole = () => {
    if (roleSent) return;
    writeChunk({ role: "assistant" });
    roleSent = true;
  };

  const reader = upstreamRes.body.getReader();
  const decoder = new TextDecoder("utf-8");
  while (true) {
    let readResult;
    try {
      readResult = await reader.read();
    } catch (err) {
      const detail = err?.message || String(err);
      // Preserve a timeout code from the fetch wrapper (first_byte_timeout /
      // stream_total_timeout) so a mid-stream stall is reported as a retryable
      // upstream timeout, not a generic interrupt. The message still carries
      // the original detail for diagnostics.
      const code = err?.code || "upstream_stream_interrupted";
      emitDiagnostic("read_error");
      console.error("[sse] upstream stream read failed", {
        model,
        eventCount,
        contentLength: contentLen,
        reasoningLength: reasoningLen,
        toolCallCount: toolCallsByIndex.size,
        finishReason,
        error: detail,
      });
      writeStructuredStreamError(res, {
        code,
        type: "api_error",
        kind: "unavailable",
        status: 502,
        failover: true,
        message: detail,
      });
      throw new Error(`${code}: ${detail}`);
    }
    const { value, done } = readResult;
    let chunkText;
    if (done) {
      if (!buffer) break;
      chunkText = buffer + "\n";
      buffer = "";
    } else {
      chunkText = decoder.decode(value, { stream: true });
    }
    buffer += chunkText;
    const parts = buffer.split(/\n/);
    buffer = parts.pop() || "";
    for (const line of parts) {
      if (line.startsWith("event:")) {
        eventName = line.slice(6).trim() || "message";
        continue;
      }
      if (!line.startsWith("data:")) continue;
      const raw = line.slice(5).trim();
      if (!raw) continue;
      frameCount += 1;
      if (eventName) eventNames.add(eventName);
      try {
        if (eventName === "error") {
          try {
            const errBody = JSON.parse(raw);
            sawError = rememberError(sawError, errBody.error || errBody);
            frameKinds.add("error");
            recordBodyShape(errBody);
            eventCount += 1;
          } catch {
            sawError = rememberError(sawError, { message: raw });
          }
          eventName = "message";
          continue;
        }
        const extracted = extractDeltaFromOuter(raw);
        if (extracted.done) {
          sawDone = true;
          frameKinds.add("done");
          continue;
        }
        const body = extracted.body;
        frameKinds.add("body");
        if (extracted.statusCode != null) statusCodes.add(Number(extracted.statusCode));
        recordBodyShape(body);
        if (!body) continue;
        eventCount += 1;
        if (usageLooksUseful(body)) {
          usageSeen = true;
          usageAcc = resolveUsage([usageAcc, body], usageAcc || {});
        }
        // Nested OpenAI-style error: { error: { message, type, code } }
        if (body.error && !body.choices) {
          sawError = rememberError(sawError, body.error);
          continue;
        }
        // Flat error payloads sometimes come as {code,message}
        if ((body.code || body.msgCode) && !body.choices) {
          sawError = rememberError(sawError, body);
          continue;
        }
        if (extracted.statusCode && Number(extracted.statusCode) >= 400 && !body.choices) {
          sawError = rememberError(sawError, body.error || body);
          continue;
        }
        const choice = body?.choices?.[0] || {};
        if (choice.finish_reason) finishReason = choice.finish_reason;
        const delta = choice.delta || {};
        const outDelta = {};
        if (delta.content) {
          contentLen += delta.content.length; contentParts.push(delta.content);
          outDelta.content = delta.content;
        }
        // Pass through structured thinking for OpenAI-compatible clients that understand it.
        if (delta.reasoning_content) {
          reasoningLen += delta.reasoning_content.length; reasoningParts.push(delta.reasoning_content);
          outDelta.reasoning_content = delta.reasoning_content;
        } else if (delta.reasoning) {
          reasoningLen += delta.reasoning.length; reasoningParts.push(delta.reasoning);
          outDelta.reasoning_content = delta.reasoning;
        }
        if (Array.isArray(delta.tool_calls) && delta.tool_calls.length) {
          outDelta.tool_calls = [];
          const assignedThisDelta = new Set();
          for (const tc of delta.tool_calls) {
            let idx = Number.isInteger(tc.index) ? tc.index : null;
            const lookupKey = tc.id || (tc.function?.name ? `name:${tc.function.name}` : "");
            if (idx == null && lookupKey) idx = anonymousToolCallIndices.get(lookupKey) ?? null;
            if (idx == null && assignedThisDelta.size === 0 && toolCallsByIndex.size === 1) {
              idx = [...toolCallsByIndex.keys()][0];
            }
            if (idx == null) {
              idx = nextToolCallIndex;
              while (toolCallsByIndex.has(idx)) idx += 1;
            }
            assignedThisDelta.add(idx);
            nextToolCallIndex = Math.max(nextToolCallIndex, idx + 1);
            if (lookupKey) anonymousToolCallIndices.set(lookupKey, idx);
            const prev = toolCallsByIndex.get(idx) || {
              id: `call_${chatId}_${idx}`,
              type: "function",
              function: { name: "", arguments: [] },
            };
            if (tc.id) prev.id = tc.id;
            if (tc.type) prev.type = tc.type;
            if (tc.function?.name) prev.function.name += tc.function.name;
            if (tc.function?.arguments) prev.function.arguments.push(tc.function.arguments);
            toolCallsByIndex.set(idx, prev);
            outDelta.tool_calls.push({
              ...tc,
              index: idx,
              id: tc.id || prev.id,
              type: tc.type || prev.type,
              ...(tc.function ? { function: tc.function } : {}),
            });
          }
        }
        if (Object.keys(outDelta).length) {
          ensureRole();
          writeChunk(outDelta);
        }
        eventName = "message";
      } catch (err) {
        parseErrorCount += 1;
        frameKinds.add("invalid");
        console.error("[sse] frame parse failed", {
          model,
          eventCount,
          error: err?.message || String(err),
        });
        eventName = "message";
      }
    }
  }

  if (sawError) {
    emitDiagnostic("provider_error");
    console.error("[sse] upstream provider error", {
      model,
      eventCount,
      code: sawError.code || sawError.type || "upstream_error",
      type: sawError.type || "api_error",
      message: String(sawError.message || sawError.localizedMessage || "").slice(0, 300),
      contentLength: contentLen,
      reasoningLength: reasoningLen,
      toolCallCount: toolCallsByIndex.size,
      finishReason,
    });
    const formatted = formatUpstreamError(sawError);
    writeStructuredStreamError(res, { ...sawError, ...formatted });
    throw new Error(
      formatted.code + ": " + formatted.message,
    );
  }

  if (!sawDone && !finishReason) {
    emitDiagnostic("incomplete");
    console.error("[sse] upstream stream ended without done", {
      model,
      eventCount,
      contentLength: contentLen,
      reasoningLength: reasoningLen,
      toolCallCount: toolCallsByIndex.size,
      finishReason,
    });
    writeStructuredStreamError(res, {
      code: "upstream_stream_incomplete",
      type: "api_error",
      kind: "unavailable",
      status: 502,
      failover: true,
      message: "upstream stream ended before [DONE]",
    });
    throw new Error("upstream_stream_incomplete: upstream stream ended before [DONE]");
  }

  emitDiagnostic("complete");
  const usage = resolveUsage(usageAcc, {
    prompt_tokens: promptTokens,
    completion_tokens: estimatedCompletion || estimateTokens(contentParts.join("") + reasoningParts.join("")),
    source: "estimate",
  });
  const promptTokensOut = usage.prompt_tokens;
  const completionTokens = usage.completion_tokens;
  const tool_calls = [...toolCallsByIndex.entries()]
    .sort((a, b) => a[0] - b[0])
    .map(([, v]) => ({
      ...v,
      function: v.function
        ? { ...v.function, arguments: Array.isArray(v.function.arguments) ? v.function.arguments.join("") : v.function.arguments }
        : v.function,
    }))
    .filter((v) => v.function?.name);
  if (!contentLen && !reasoningLen && tool_calls.length === 0) {
    console.error("[sse] empty upstream", {
      model,
      promptTokens,
      sawError: Boolean(sawError),
      eventCount,
      finishReason,
    });
    writeStructuredStreamError(res, {
      code: "upstream_empty",
      type: "api_error",
      kind: "unavailable",
      status: 502,
      failover: true,
      message: "upstream returned empty content (possible context overflow / silent reject)",
    });
    throw new Error("upstream_empty: upstream returned empty content (possible context overflow / silent reject)");
  }
  const finalReason = finishReason || (tool_calls.length ? "tool_calls" : "stop");
  writeChunk({}, finalReason);
  // Final usage chunk (OpenAI stream_options.include_usage style) so billing can record tokens.
  res.write(
    `data: ${JSON.stringify({
      id: chatId,
      object: "chat.completion.chunk",
      created,
      model,
      choices: [],
      usage: {
        prompt_tokens: promptTokensOut,
        completion_tokens: completionTokens,
        total_tokens: usage.total_tokens,
        source: usage.source,
        ...(usage.cache_read_tokens != null ? { cache_read_tokens: usage.cache_read_tokens } : {}),
        ...(usage.cache_write_tokens != null ? { cache_write_tokens: usage.cache_write_tokens } : {}),
        ...(usage.prompt_tokens_details ? { prompt_tokens_details: usage.prompt_tokens_details } : {}),
        ...(usage.credits != null ? { credits: usage.credits } : {}),
      },
    })}\n\n`,
  );
  res.write("data: [DONE]\n\n");
  return {
    model,
    content: contentParts.join(""),
    reasoning: reasoningParts.join(""),
    id: chatId,
    promptTokens: promptTokensOut,
    completionTokens,
    usage,
    tool_calls,
    finish_reason: finalReason,
  };
}