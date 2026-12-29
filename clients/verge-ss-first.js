// Clash Verge 单订阅扩展脚本。只调整 NodeHub 双节点自动组的顺序及检测周期。
// 保留手动选项、分流规则和节点凭据。单节点与动态代理集继续使用原配置。
function main(config, profileName) {
  const groups = config["proxy-groups"];
  const nodes = config.proxies;
  if (!Array.isArray(groups) || !Array.isArray(nodes)) return config;

  let reality, ss;
  for (const node of nodes) {
    if (node.name === "Reality" && node.type === "vless") reality = node;
    if (node.name === "SS2022" && node.type === "ss") ss = node;
  }
  if (!reality || !ss || !ss.server || reality.server !== ss.server) return config;

  for (const group of groups) {
    if (group.name !== "自动切换" || group.type !== "fallback" || group.use) continue;
    const order = group.proxies;
    if (!Array.isArray(order) || order.length !== 2 ||
        !order.includes("Reality") || !order.includes("SS2022")) continue;
    group.proxies = ["SS2022", "Reality"];
    group.interval = 30;
    group.timeout = 4000;
    group.lazy = false;
  }
  return config;
}
