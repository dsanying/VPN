import { regionDisplayName } from './nodeDisplayCache';
import { indexedServer } from './nodeDisplayCache';
import { useTranslation } from 'react-i18next';
import { nodeRegionCode, nodeRegionEvidence } from '@shared/node-identity';
import { countryCodeFromText } from '@shared/country';
import { useAppStore } from '@/store/app-store';

/**
 * Read the backend measurement cache; rendering never triggers a region lookup.
 * 实测地区缺失时按节点名称推断（显示层）——否则未测速前所有节点都是地球图标，
 * 而名称里明明写着「英国/日本/美国」。推断结果由 inferred=true 标注，工具提示如实说明。
 */
export function useNodeRegion(nodeId: string) {
  const { t, i18n } = useTranslation();
  const detail = useAppStore(state => state.probeDetails[nodeId]);
  const nodeName = useAppStore(state => indexedServer(state.config?.servers, nodeId)?.name);
  const evidence = nodeRegionEvidence(detail);
  const measured = nodeRegionCode(detail);
  const inferredCode = measured ? undefined : countryCodeFromText(nodeName);
  const code = measured ?? inferredCode;
  const name = code ? regionDisplayName(i18n.language, code) : undefined;
  return {
    detail,
    evidence,
    code,
    inferred: !measured && !!inferredCode,
    name: name ?? t('common.vocab.unidentified'),
  };
}
