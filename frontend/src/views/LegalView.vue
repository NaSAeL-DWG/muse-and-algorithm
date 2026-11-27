<script setup lang="ts">
import { computed } from 'vue'
import SalonDecoration from '../components/SalonDecoration.vue'

const props = defineProps<{ kind: 'privacy' | 'terms' }>()
interface LegalDocument {
  title: string
  english: string
  updatedAt: string
  intro: string
  sections: { title: string; paragraphs: string[]; links?: { title: string; url: string }[] }[]
}
const privacy: LegalDocument = {
  title: '隐私协议', english: 'PRIVACY & TRUST',
  updatedAt: '2026 年 10 月 31 日',
  intro: '让灵感自由生长，也让每一份信息的去向清楚可见。这里说明你参与「缪斯与算法」时，哪些信息会被处理，以及如何联系活动组织者。',
  sections: [
    { title: '参与时，我们会处理什么', paragraphs: [
      '本沙龙通过匿名会话提供创作服务，无需注册个人账号。你提交的署名、文字描述与画风选择，会与生成任务、作品、审核结果及时间记录关联，用于完成创作、恢复任务和组织展览。建议使用昵称，避免在署名或描述中填写学号、手机号、住址及其他私密信息。',
      '浏览器会保存必要的会话 Cookie，使你能够查看自己的创作记录，并在本地保存署名与提交中的任务信息，方便填写和恢复请求。服务还会处理请求与连接信息，用于限流、排障和维护运行安全。清除浏览器数据或更换设备，可能使你无法继续访问原会话的个人记录。',
    ] },
    { title: 'AI 服务与内容检查', paragraphs: [
      '使用 AI 绘图时，文字描述与画风组合后的提示词会发送给活动配置的绘图服务。开启 AI 文字审核时，仅你填写的提示词会作为待审内容发送给审核服务；开启 AI 图片审核时，生成图片会发送给审核服务。具体服务由活动管理员配置，可向现场工作人员了解本场活动使用的供应商。',
      '第三方服务也会依其自身规则处理收到的内容，请在提交前了解相关说明。使用“灵感盲盒”时，图片从已检查的素材图库中选取；文字仍可能按本场设置接受审核。',
    ] },
    { title: '提交安全验证', paragraphs: [
      '活动启用安全验证时，提交创作前会按管理员当前配置加载腾讯云验证码或阿里云号码认证服务的图形认证 SDK，并完成人机验证。腾讯云验证码或阿里云图形认证及其技术服务组件会为识别异常请求和保障服务安全，处理网络 IP、浏览器与设备环境、验证过程中的交互行为等风险识别信息；具体处理范围与方式以对应供应商的服务说明为准。',
      '验证成功后，浏览器把本次验证凭证交给本站服务端，由服务端向对应供应商核验。原始验证凭证仅在页面内存和当前核验请求中使用。关闭验证窗口后，可以继续编辑并重新提交创作。',
      '本站保存服务端认证记录，包括验证时间、供应商、配置版本、用途、活动、结果、耗时、脱敏错误信息、关联请求及已受理任务编号，用于安全排障和服务端认证统计；同时保存凭证的不可逆摘要及消费关联以防重复使用。认证历史随服务保存，后续清理通过显式归档处理。记录中不保存完整票据、原始签名、密钥、原始 IP 或创作提示词。',
    ], links: [
      { title: '腾讯云验证码 Web 客户端接入说明', url: 'https://cloud.tencent.com/document/product/1110/36841' },
      { title: '阿里云图形认证 H5 客户端说明', url: 'https://help.aliyun.com/zh/pnvs/developer-reference/integrate-the-sdk-with-h5-pages' },
    ] },
    { title: '哪些内容会公开', paragraphs: [
      '符合发布条件的作品及其署名、题跋等展示信息，会进入活动网页与现场大屏，也可出现在收藏海报中。公开作品可能被其他访客浏览或保存，请提交适合公开展览的内容。审核未通过的图片只向授权管理人员提供。撤展会移除网页展示并停止签发新的访问链接，已经签发的短期链接可能在到期前继续有效，已经下载的文件不会自动撤回。',
    ] },
    { title: '图片存储与下载', paragraphs: [
      '启用国内图片节点时，绘图结果、展示图片和收藏海报由国内节点处理并保存在腾讯云轻量对象存储，主服务保存作品文字、审核记录及对象索引。浏览器通过短期授权链接直接访问图片，存储服务会处理完成这些请求所需的网络连接信息。图片与海报允许浏览器缓存五小时，已经缓存的内容可能在授权链接到期或作品撤展后继续被本机读取，直到缓存到期。',
      '活动二维码可以继续使用组织者配置的 CDN 图片地址，也可以使用上传的素材。制作收藏海报时，国内节点按当前活动配置读取作品和二维码并合成海报。图片存储、CDN 与绘图及审核服务分别承担对应的内容处理环节。',
    ] },
    { title: '访问统计与性能分析', paragraphs: [
      '开源默认构建版本未内置第三方访问统计或性能分析脚本，访问记录仅用于服务端限流、排障与运行安全。',
      '如活动部署方自行接入 Cloudflare Web Analytics 等第三方统计服务，应按实际接入方式更新本页说明并标明数据采集范围。',
    ] },
    { title: '留存与个人请求', paragraphs: [
      '活动结束后，已发布馆藏可能继续提供只读浏览。作品、提示词、审核及管理记录会随活动保存或归档，当前服务没有统一的自动到期清理周期；本场的留存安排请向活动组织者确认。',
      '如需查阅、更正与你相关的信息，或提出撤展、删除及其他隐私请求，请联系现场工作人员，或通过协会官网公布的渠道联系组织者。提供活动名称、馆藏编号及必要的归属线索，有助于核实和处理；请勿发送会话 Cookie 或管理员密码。',
    ] },
    { title: '未成年人及说明更新', paragraphs: [
      '未满十四周岁的参与者，请在监护人指导下阅读本说明，并由监护人联系组织者确认参与安排。涉及个人信息的处理方式发生变化时，组织者应更新本页及相关活动告知。',
    ] },
  ],
}
const terms: LegalDocument = {
  title: '使用条款', english: 'CREATE WITH CARE',
  updatedAt: '2026 年 10 月 22 日',
  intro: '这里是一间由文字、算法与想象共同搭建的校园画廊。请带着好奇心参与，也为彼此留出友善、尊重与安全的空间。',
  sections: [
    { title: '关于这场沙龙', paragraphs: [
      '「缪斯与算法」用于校园数字艺术体验。你可以填写署名与文字描述、选择画风，并在作品符合发布条件后查看、保存图片及制作海报。开放时间、可用画风与服务容量，以当前活动页面和现场说明为准。',
      'AI 生成结果具有随机性，可能与描述存在差异。“灵感盲盒”使用预先准备的图片，文字作为本次作品的题跋。作品适合作为创意交流素材，涉及事实、专业判断或商业用途时，请自行进一步核实。',
    ] },
    { title: '友善创作与内容边界', paragraphs: [
      '请提交你有权使用的文字和创意，尊重他人的隐私、肖像、著作权及其他合法权益。避免冒用他人身份，或提交侮辱骚扰、歧视、暴力、色情、违法及不适合校园公共展示的内容。',
      '请正常使用排队与生成服务，保持合理的请求频率。恶意刷量、绕过内容检查、攻击服务或干扰其他参与者的行为，可能被限制访问。',
    ] },
    { title: '作品展示与使用', paragraphs: [
      '提交创作前，请确认你愿意让符合发布条件的作品及署名、题跋用于本场活动的网页画廊、现场大屏与收藏海报。需要撤展或提出权利异议时，可联系活动组织者处理。',
      '本服务不以参与活动为由要求你转让已有内容的权利。AI 作品的具体权利归属与可用范围，取决于适用规则、内容来源及供应商条款；保存或下载作品不等于取得对他人作品、商标或人物形象的使用许可。分享时请如实说明 AI 辅助或灵感盲盒来源。',
    ] },
    { title: '审核、撤展与服务状态', paragraphs: [
      '作品按活动配置经过关键词检查及可选的 AI 前后审核。自动审核可能出现误判，管理员会巡视已发布内容，并可对不适合公开展示的作品撤展。你可以在自己的创作记录中查看状态及撤展说明，也可联系工作人员说明情况。',
      '网络、供应商状态与现场容量可能造成排队、失败或生成结果暂时无法确认。请先查看任务状态，避免连续重复提交。活动结束后通常停止新的创作，历史访问范围由组织者管理。',
    ] },
    { title: '交流与反馈', paragraphs: [
      '如果你发现内容侵权、个人信息泄露或服务异常，请向现场工作人员反馈，或通过湖北大学互联网应用协会官网公布的渠道联系。附上活动名称、作品编号及问题描述，可以帮助组织者更快定位。',
    ] },
  ],
}
const document = computed(() => props.kind === 'privacy' ? privacy : terms)
</script>

<template>
  <div class="legal-page">
    <SalonDecoration />
    <main class="legal-paper">
      <RouterLink class="legal-back" to="/">← 返回沙龙</RouterLink>
      <header>
        <p class="eyebrow">{{ document.english }}</p>
        <h1>{{ document.title }}</h1>
        <p class="legal-version">缪斯与算法 · {{ document.updatedAt }} · 试行版</p>
        <p class="legal-intro">{{ document.intro }}</p>
      </header>
      <nav class="legal-tabs" aria-label="协议切换">
        <RouterLink to="/privacy" :aria-current="kind === 'privacy' ? 'page' : undefined">隐私协议</RouterLink>
        <RouterLink to="/terms" :aria-current="kind === 'terms' ? 'page' : undefined">使用条款</RouterLink>
      </nav>
      <section v-for="(section, index) in document.sections" :key="section.title">
        <h2><span>{{ String(index + 1).padStart(2, '0') }}</span>{{ section.title }}</h2>
        <p v-for="paragraph in section.paragraphs" :key="paragraph">{{ paragraph }}</p>
        <ul v-if="section.links" class="legal-references">
          <li v-for="link in section.links" :key="link.url"><a :href="link.url" target="_blank" rel="noopener noreferrer">{{ link.title }} ↗</a></li>
        </ul>
      </section>
      <div class="legal-contact">
        <span>让灵感被看见，也让每一位参与者被尊重。</span>
        <a href="https://www.hubuiaa.tech" target="_blank" rel="noopener noreferrer">协会官网 ↗</a>
      </div>
    </main>
  </div>
</template>

<style scoped>
.legal-page { position: relative; min-height: 100svh; padding: 48px 20px; }
.legal-paper { position: relative; z-index: 1; max-width: 860px; margin: 0 auto; padding: clamp(24px, 5vw, 64px); background: #fffcf5f5; border: 1px solid var(--border-warm); box-shadow: 0 20px 70px #59472c08; }
.legal-back { display: inline-block; margin-bottom: 40px; color: var(--ink-muted); font-size: 13px; text-underline-offset: 4px; }
h1 { font-size: clamp(32px, 5vw, 46px); font-weight: 500; margin: 16px 0; }
.legal-version { color: var(--ink-muted); font-family: var(--font-admin); font-size: 12px; }
.legal-intro { margin: 28px 0; line-height: 2; }
.legal-tabs { display: flex; gap: 24px; border-bottom: 1px solid var(--border-warm); margin: 30px 0 40px; }
.legal-tabs a { padding: 0 0 12px; color: var(--ink-muted); text-decoration: none; }
.legal-tabs a[aria-current='page'] { color: #73562b; border-bottom: 2px solid var(--antique-gold); }
section { margin: 32px 0; }
h2 { display: flex; align-items: baseline; gap: 14px; font-size: 20px; font-weight: 500; }
h2 span { color: #9c835a; font-family: var(--font-admin); font-size: 12px; letter-spacing: 0.08em; }
section p { font-size: 14px; line-height: 2.1; overflow-wrap: anywhere; }
.legal-references { padding-left: 20px; font-size: 13px; line-height: 2; }
.legal-references a { color: #73562b; text-underline-offset: 4px; overflow-wrap: anywhere; }
.legal-contact { display: flex; flex-wrap: wrap; justify-content: space-between; gap: 16px; border-top: 1px solid var(--border-warm); padding-top: 24px; font-size: 12px; color: var(--ink-muted); line-height: 1.8; }
.legal-contact a { color: inherit; text-underline-offset: 4px; }
@media (max-width: 600px) { .legal-page { padding: 20px 12px; } .legal-back { margin-bottom: 24px; } h2 { font-size: 18px; } }
</style>
