/** Country identifiers come from the platform ICU data, never the device language/time zone. */
const countryNames = new Intl.DisplayNames(['en'], { type: 'region', fallback: 'none' });
const chineseNames = new Intl.DisplayNames(['zh-CN'], { type: 'region', fallback: 'none' });
// Current ISO alpha-2 codes only: ICU also accepts retired aliases (e.g. DD -> Germany).
const COUNTRIES = new Set(
  'AD AE AF AG AI AL AM AO AQ AR AS AT AU AW AX AZ BA BB BD BE BF BG BH BI BJ BL BM BN BO BQ BR BS BT BV BW BY BZ CA CC CD CF CG CH CI CK CL CM CN CO CR CU CV CW CX CY CZ DE DJ DK DM DO DZ EC EE EG EH ER ES ET FI FJ FK FM FO FR GA GB GD GE GF GG GH GI GL GM GN GP GQ GR GS GT GU GW GY HK HM HN HR HT HU ID IE IL IM IN IO IQ IR IS IT JE JM JO JP KE KG KH KI KM KN KP KR KW KY KZ LA LB LC LI LK LR LS LT LU LV LY MA MC MD ME MF MG MH MK ML MM MN MO MP MQ MR MS MT MU MV MW MX MY MZ NA NC NE NF NG NI NL NO NP NR NU NZ OM PA PE PF PG PH PK PL PM PN PR PS PT PW PY QA RE RO RS RU RW SA SB SC SD SE SG SH SI SJ SK SL SM SN SO SR SS ST SV SX SY SZ TC TD TF TG TH TJ TK TL TM TN TO TR TT TV TW TZ UA UG UM US UY UZ VA VC VE VG VI VN VU WF WS YE YT ZA ZM ZW'.split(
    ' '
  )
);

export function normalizeCountryCode(value: unknown): string | undefined {
  if (typeof value !== 'string') return undefined;
  const code = value.trim().toUpperCase();
  if (!COUNTRIES.has(code)) return undefined;
  return countryNames.of(code) ? code.toLowerCase() : undefined;
}

/** IPIP returns Chinese country names; resolve all recognized countries, including HK/MO/TW. */
// ---- 显示层地区推断（节点名称 → 国家代码） ----------------------------------------------
// 仅用于「尚无实测出口地区」时的旗帜展示；工具提示会明确标注「名称推断」。绝不参与路由/测速判断。
const REGION_ALIASES: Record<string, string> = {
  香港: 'hk',
  澳门: 'mo',
  中国香港: 'hk',
  中国澳门: 'mo',
  'hong kong': 'hk',
  macao: 'mo',
  macau: 'mo',
  uk: 'gb',
};
// 常见城市缩写与 ISO 码冲突（LA=老挝，但节点名里几乎总指洛杉矶）——名称匹配优先，这些码不参与前缀推断。
const AMBIGUOUS_CODES = new Set(['la']);
let regionNames: Map<string, string> | undefined;
const regionTextCache = new Map<string, string | undefined>();
function regionNameIndex(): Map<string, string> {
  if (regionNames) return regionNames;
  const index = new Map<string, string>();
  for (const code of COUNTRIES) {
    const lower = code.toLowerCase();
    const zh = chineseNames.of(code);
    const en = countryNames.of(code);
    if (zh) index.set(zh.toLowerCase(), lower);
    if (en) index.set(en.toLowerCase(), lower);
  }
  for (const [alias, code] of Object.entries(REGION_ALIASES)) index.set(alias.toLowerCase(), code);
  regionNames = index;
  return index;
}
/**
 * 从节点名称推断地区代码（显示层，最长名称匹配优先，其次大写 ISO 前缀）。
 * 例：`英国-优化2`→gb、`美国LA-优化2-GPT`→us、`日本-优化`→jp、`台湾-优`→tw、`US 01`→us。
 */
export function countryCodeFromText(value: unknown): string | undefined {
  if (typeof value !== 'string') return undefined;
  const text = value.trim();
  if (!text) return undefined;
  if (regionTextCache.has(text)) return regionTextCache.get(text);
  const lower = text.toLowerCase();
  let bestName = '';
  let bestCode: string | undefined;
  for (const [name, code] of regionNameIndex()) {
    if (name.length <= bestName.length) continue;
    const at = lower.indexOf(name);
    if (at === 0 || (at > 0 && !/[a-z0-9]/.test(lower[at - 1]!))) {
      bestName = name;
      bestCode = code;
    }
  }
  if (!bestCode) {
    const token = /^([A-Za-z]{2})(?=$|[^A-Za-z])/.exec(text);
    const code = token?.[1]?.toLowerCase();
    if (code && !AMBIGUOUS_CODES.has(code)) bestCode = normalizeCountryCode(code);
  }
  if (regionTextCache.size >= 2048) regionTextCache.clear();
  regionTextCache.set(text, bestCode);
  return bestCode;
}

export function countryFromChineseLocation(location: readonly string[]): string | undefined {
  if (location[0] === '中国') {
    const territory = { 香港: 'hk', 澳门: 'mo', 台湾: 'tw' }[location[1]];
    return territory ?? 'cn';
  }
  for (let a = 65; a <= 90; a++) {
    for (let b = 65; b <= 90; b++) {
      const code = String.fromCharCode(a, b);
      if (normalizeCountryCode(code) && chineseNames.of(code) === location[0])
        return code.toLowerCase();
    }
  }
  return undefined;
}
