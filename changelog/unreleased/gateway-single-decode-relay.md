### English

- Relay OpenAI / Anthropic streams decode each upstream chunk once and share it with the accumulator and converter, instead of parsing the same frame three times.
- Error-frame detection on the relay path is a typed probe with a cheap key pre-scan, so ordinary content deltas never build a map of dynamic values.
- Usage accounting is skipped for frames that cannot contain a usage object, and SSE events are written through one pooled buffer instead of formatting each field separately.

### 中文

- OpenAI / Anthropic 流式中继每帧只解码一次，并与累加器、转换器共用结果，不再对同一帧解析三次。
- 中继链路的错误帧判定改为类型化探测加廉价关键字预扫描，普通内容增量不再构造动态 map。
- 不含 usage 对象的帧直接跳过用量统计；SSE 事件改为走一个池化缓冲写出，不再逐字段格式化输出。
