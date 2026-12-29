// 使用合成配置在独立上下文验证 Clash Verge 的单订阅扩展，不读真实配置或凭据。
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import { runInNewContext } from "node:vm";

const script = readFileSync(new URL("./verge-ss-first.js", import.meta.url), "utf8");
const enhance = runInNewContext(script + "\nmain");

// 构造与 NodeHub 双线路相同的选择组、自动组和无关规则。
function fixture() {
  return {
    proxies: [
      { name: "Reality", type: "vless", server: "192.0.2.1" },
      { name: "SS2022", type: "ss", server: "192.0.2.1" },
    ],
    "proxy-groups": [
      { name: "线路选择", type: "select", proxies: ["自动切换", "Reality", "SS2022", "DIRECT"] },
      { name: "自动切换", type: "fallback", proxies: ["Reality", "SS2022"], interval: 60, timeout: 5000, lazy: false },
    ],
    rules: ["MATCH,线路选择"],
  };
}

// 重复加载不改变已有的手选线路、节点和分流规则。
test("仅调整自动组，可重复运行", () => {
  const config = fixture();
  const expected = fixture();
  Object.assign(expected["proxy-groups"][1], {
    proxies: ["SS2022", "Reality"], interval: 30, timeout: 4000,
  });
  assert.deepEqual(structuredClone(enhance(enhance(config))), expected);
});

// 订阅变化时禁止添加不存在的节点或覆盖自定义组。
test("单节点、不同服务器、代理集和自定义组保留原状", () => {
  const single = fixture(), other = fixture(), provider = fixture(), custom = fixture();
  single.proxies.pop();
  other.proxies[0].server = "192.0.2.2";
  provider["proxy-groups"][1].use = ["NodeHub"];
  custom["proxy-groups"][1].proxies.push("DIRECT");
  for (const input of [single, other, provider, custom, {}]) {
    const before = structuredClone(input);
    assert.deepEqual(enhance(input), before);
  }
});
