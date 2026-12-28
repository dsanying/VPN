import { ruleConditions } from './rules';
import type { UserConfig } from './types';

/** Remove obsolete runtime controls at every configuration boundary. */
export function clearRetiredRuntimeSettings(config: UserConfig): boolean {
  let changed = false;
  const raw = config as unknown as Record<string, unknown>;
  for (const key of [
    'autoCheckUpdate',
    'autoUpdateCore',
    'mainSessionViaProxy',
    'autoUpdateSubscriptionOnStart',
    'subscriptionUpdateIntervalHours',
    'blockQuic',
    'speedTestUrl',
    'logLevel',
    'diagnosticCapture',
    'helperPromptDismissed',
    'helperDisabledPromptDismissed',
    'helperUpgradePromptDismissed',
  ]) {
    if (key in raw) {
      delete raw[key];
      changed = true;
    }
  }
  const dns = config.dnsConfig as unknown as Record<string, unknown> | undefined;
  for (const key of ['enableFakeIp', 'fakeIpToggleMigrated', 'fakeIpTunAutoEnable']) {
    if (dns && key in dns) {
      delete dns[key];
      changed = true;
    }
  }
  return changed;
}

/** Explicit removal, not compatibility: obsolete resources and dependent rules are discarded. */
export function clearRetiredConfigData(config: UserConfig): boolean {
  let changed = clearRetiredRuntimeSettings(config);
  const raw = config as unknown as Record<string, unknown>;
  for (const key of [
    'ruleResources',
    'ruleResourceAutoUpdate',
    'ruleResourceUpdateIntervalHours',
    'builtinGeoMeta',
    'subscriptionProxyPolicy',
    'subscriptionUpdateViaProxy',
    'subscriptionUserAgent',
  ]) {
    if (key in raw) {
      delete raw[key];
      changed = true;
    }
  }
  for (const subscription of Array.isArray(config.subscriptions) ? config.subscriptions : []) {
    if (!subscription || typeof subscription !== 'object') continue;
    const source = subscription as unknown as Record<string, unknown>;
    for (const key of ['updateViaProxy', 'userAgent', 'protocolPreference']) {
      if (key in source) {
        delete source[key];
        changed = true;
      }
    }
  }
  const rawRules = Array.isArray(config.customRules) ? config.customRules : [];
  const rules = rawRules.filter((rule) => {
    if (!rule || typeof rule !== 'object') return true; // Leave malformed entries to validateConfig.
    const conditions = ruleConditions(rule);
    return !conditions.some(
      (condition) =>
        condition &&
        typeof condition === 'object' &&
        ['geosite', 'geoip', 'ruleSet'].includes(condition.type)
    );
  });
  if (rules.length !== rawRules.length) {
    config.customRules = rules;
    changed = true;
  }
  if (Array.isArray(config.customRuleSets) && config.customRuleSets.length) {
    config.customRuleSets = [];
    changed = true;
  }
  const rawPresets = Array.isArray(config.customAppPresets) ? config.customAppPresets : [];
  const presets = rawPresets
    .filter((preset) => preset && typeof preset === 'object' && preset.installedApplication)
    .map((preset) => {
      const geosite = Array.isArray(preset.geositeTags) ? preset.geositeTags : [];
      const geoip = Array.isArray(preset.geoipTags) ? preset.geoipTags : [];
      if (geosite.length || geoip.length) {
        changed = true;
        return { ...preset, geositeTags: [], geoipTags: undefined };
      }
      return preset;
    });
  if (presets.length !== rawPresets.length) changed = true;
  if (changed && config.customAppPresets) config.customAppPresets = presets;
  const installedIds = new Set(presets.map((preset) => preset.id));
  const rawApps = Array.isArray(config.appRules) ? config.appRules : [];
  const apps = rawApps.filter(
    (rule) => rule && typeof rule === 'object' && installedIds.has(rule.appId)
  );
  if (apps.length !== rawApps.length) {
    config.appRules = apps;
    changed = true;
  }
  return changed;
}
