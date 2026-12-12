import H5AudioPlayer, { RHAP_UI } from 'react-h5-audio-player'
import {
  CaretRightOutlined,
  PauseOutlined,
  SoundOutlined,
  AudioMutedOutlined,
  ReloadOutlined,
} from '@ant-design/icons'
import 'react-h5-audio-player/lib/styles.css'

// 音频播放器。
//
// 用 react-h5-audio-player 而不是裸 <audio controls>：
// 浏览器原生的控件样式五花八门（Safari 是圆角胶囊、Chrome 是灰条），
// 和深色界面完全不搭，也没法统一进度条 / 时间 / 音量的位置。
// 这个库把播放/进度/时间/音量都拆成可替换的模块，
// 我们再在 styles.css 里覆盖成站内的深色风格。
//
// 只暴露「播放/暂停 + 进度 + 时间 + 音量」这几项必要控件：
// 不要倍速、循环、上一首/下一首——分享单条音频时那些都是噪音。

interface Props {
  src: string
  title?: string
  /** 紧凑模式：用于空间有限的行内场景，隐藏音量条。 */
  compact?: boolean
}

export default function AudioPlayer({ src, title, compact }: Props) {
  return (
    <H5AudioPlayer
      // 换歌（不同卡片）时不要自动接着播上一条
      autoPlayAfterSrcChange={false}
      src={src}
      preload="metadata"
      layout="horizontal"
      showJumpControls={false}
      showSkipControls={false}
      showDownloadProgress={false}
      // 只留必要控件；音量在紧凑模式下省掉，给进度条腾位置
      customProgressBarSection={[RHAP_UI.CURRENT_TIME, RHAP_UI.PROGRESS_BAR, RHAP_UI.DURATION]}
      customControlsSection={[
        RHAP_UI.MAIN_CONTROLS,
        ...(compact ? [] : [RHAP_UI.VOLUME_CONTROLS]),
      ]}
      customIcons={{
        play: <CaretRightOutlined />,
        pause: <PauseOutlined />,
        loop: <ReloadOutlined />,
        volume: <SoundOutlined />,
        volumeMute: <AudioMutedOutlined />,
      }}
      i18nAriaLabels={{
        player: title ? `音频：${title}` : '音频播放器',
        play: '播放',
        pause: '暂停',
        volume: '音量',
        volumeMute: '静音',
        progressControl: '进度',
      }}
      className="jr-audio"
    />
  )
}
