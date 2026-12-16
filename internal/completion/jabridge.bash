_jabridge_equalizer_completion() {
    local half amount sign value
    local -a values=()
    for ((half=-72; half<=24; half++)); do
        sign=''
        amount=$half
        if (( amount < 0 )); then
            sign='-'
            amount=$((-amount))
        fi
        value="${sign}$((amount / 2))"
        if (( amount % 2 )); then
            value+='.5'
        fi
        values+=("$value")
    done
    mapfile -t COMPREPLY < <(compgen -W "${values[*]}" -- "$1")
}

_jabridge_completion() {
    local current
    current="${COMP_WORDS[COMP_CWORD]}"
    COMPREPLY=()

    if (( COMP_CWORD == 1 )); then
        mapfile -t COMPREPLY < <(compgen -W 'status battery busylight clock diagnose debug history buttons settings model models headset sound use firmware update setup service ipc completion daemon --daemon --version --licenses --help' -- "$current")
        return
    fi

    case "${COMP_WORDS[1]}" in
        busylight)
            if (( COMP_CWORD == 2 )); then
                mapfile -t COMPREPLY < <(compgen -W 'auto on off status --json --help' -- "$current")
            elif (( COMP_CWORD == 3 )); then
                if [[ "${COMP_WORDS[2]}" == "--json" ]]; then
                    mapfile -t COMPREPLY < <(compgen -W 'auto on off status' -- "$current")
                elif [[ "${COMP_WORDS[2]}" != "--help" && "${COMP_WORDS[2]}" != "-h" && "${COMP_WORDS[2]}" != "help" ]]; then
                    mapfile -t COMPREPLY < <(compgen -W '--json --help' -- "$current")
                fi
            fi
            ;;
        clock)
            if (( COMP_CWORD == 2 )); then
                mapfile -t COMPREPLY < <(compgen -W 'sync --json --help' -- "$current")
            elif [[ "${COMP_WORDS[2]}" == "sync" && $COMP_CWORD -eq 3 ]]; then
                mapfile -t COMPREPLY < <(compgen -W '--json --help' -- "$current")
            elif [[ "${COMP_WORDS[2]}" == "--json" && $COMP_CWORD -eq 3 ]]; then
                mapfile -t COMPREPLY < <(compgen -W 'sync' -- "$current")
            fi
            ;;
        models)
            if (( COMP_CWORD == 2 )); then
                mapfile -t COMPREPLY < <(compgen -W '--all --help' -- "$current")
            fi
            ;;
        headset)
            if (( COMP_CWORD == 2 )); then
                mapfile -t COMPREPLY < <(compgen -W 'volume --help' -- "$current")
            elif [[ "${COMP_WORDS[2]}" == "volume" && $COMP_CWORD -eq 3 ]]; then
                mapfile -t COMPREPLY < <(compgen -W 'get info 0 10 20 30 40 50 60 70 80 90 100 --help' -- "$current")
            fi
            ;;
        history)
            if (( COMP_CWORD == 2 )); then
                mapfile -t COMPREPLY < <(compgen -W 'clear --help' -- "$current")
            fi
            ;;
        debug)
            if [[ "${COMP_WORDS[COMP_CWORD-1]}" == "--output" ]]; then
                mapfile -t COMPREPLY < <(compgen -f -- "$current")
            else
                mapfile -t COMPREPLY < <(compgen -W '--output --buttons --buttons=false --guided --dect-image-info --help' -- "$current")
            fi
            ;;
        buttons)
            if [[ "${COMP_WORDS[COMP_CWORD-1]}" == "--seconds" ]]; then
                COMPREPLY=()
            elif (( COMP_CWORD == 2 )); then
                mapfile -t COMPREPLY < <(compgen -W 'status on off watch --seconds --help' -- "$current")
            fi
            ;;
        update)
            mapfile -t COMPREPLY < <(compgen -W '--check --prerelease --help' -- "$current")
            ;;
        completion)
            if (( COMP_CWORD == 2 )); then
                mapfile -t COMPREPLY < <(compgen -W 'bash' -- "$current")
            fi
            ;;
        ipc)
            if (( COMP_CWORD == 2 )); then
                mapfile -t COMPREPLY < <(compgen -W 'ping devices battery busylight sound buttons settings set select bt watch capabilities --help' -- "$current")
                return
            fi
            if [[ "${COMP_WORDS[2]}" == "bt" && $COMP_CWORD -eq 3 ]]; then
                mapfile -t COMPREPLY < <(compgen -W 'search status stop connect --help' -- "$current")
                return
            fi
            if [[ "${COMP_WORDS[2]}" == "busylight" && $COMP_CWORD -eq 3 ]]; then
                mapfile -t COMPREPLY < <(compgen -W 'auto on off' -- "$current")
                return
            fi
            if [[ ("${COMP_WORDS[2]}" == "settings" || "${COMP_WORDS[2]}" == "set") && $COMP_CWORD -eq 3 ]]; then
                mapfile -t COMPREPLY < <(compgen -W 'dongle headset controller' -- "$current")
                return
            fi
            if [[ "${COMP_WORDS[2]}" == "set" && $COMP_CWORD -eq 4 ]]; then
                if [[ "${COMP_WORDS[3]}" == "dongle" ]]; then
                    mapfile -t COMPREPLY < <(compgen -W 'auto-pairing prioritize-computer-audio dedicated-call bluetooth-radio softphone-integration preferred-connection-mode computer-audio wireless-range headset-ringer' -- "$current")
                elif [[ "${COMP_WORDS[3]}" == "controller" ]]; then
                    mapfile -t COMPREPLY < <(compgen -W 'controller-name controller-ringtone controller-ringer-volume smart-ringer call-button mute-button three-dot-button four-dot-button speed-dial speed-dial-2' -- "$current")
                else
                    mapfile -t COMPREPLY < <(compgen -W 'noise-control noise-cycle hearthrough-level answer-on-undock wind-noise-reduction spatial-call-audio spatial-media-audio sidetone in-call-busylight on-head-detection music-mode auto-answer-on-head auto-pause-music reverse-stereo smart-ringer boom-arm-answer auto-reject-call button-sounds firmware-upgrade-lock prioritize-computer-audio headset-ringer headset-name device-name controller-name bluetooth-name speed-dial speed-dial-2 softphone-integration intellitone-level sidetone-level voice-prompts controller-ringer-volume controller-ringtone boom-arm-action boom-arm-guidance audio-protection auto-sleep power-saving equalizer-60hz equalizer-250hz equalizer-1khz equalizer-4khz equalizer-7.6khz mute-reminder sound-mode call-button mute-button three-dot-button four-dot-button' -- "$current")
                fi
                return
            fi
            if [[ "${COMP_WORDS[2]}" == "set" && $COMP_CWORD -eq 5 ]]; then
                case "${COMP_WORDS[4]}" in
                    headset-ringer)
                        mapfile -t COMPREPLY < <(compgen -W 'off on' -- "$current")
                        ;;
                    wireless-range)
                        mapfile -t COMPREPLY < <(compgen -W 'normal low very-low' -- "$current")
                        ;;
                    preferred-connection-mode)
                        mapfile -t COMPREPLY < <(compgen -W 'wideband-mono super-wideband-mono super-wideband-stereo' -- "$current")
                        ;;
                    computer-audio)
                        mapfile -t COMPREPLY < <(compgen -W 'disabled enabled' -- "$current")
                        ;;
                    intellitone-level)
                        mapfile -t COMPREPLY < <(compgen -W '79-db 82-db 85-db 88-db 91-db' -- "$current")
                        ;;
                    sidetone-level)
                        mapfile -t COMPREPLY < <(compgen -W '-9-db -6-db -3-db 0-db 3-db 6-db' -- "$current")
                        ;;
                    noise-control)
                        mapfile -t COMPREPLY < <(compgen -W 'off hearthrough anc' -- "$current")
                        ;;
                    hearthrough-level)
                        mapfile -t COMPREPLY < <(compgen -W 'level-1 level-2 level-3' -- "$current")
                        ;;
                    voice-prompts)
                        mapfile -t COMPREPLY < <(compgen -W 'tones voice on off' -- "$current")
                        ;;
                    controller-ringer-volume)
                        mapfile -t COMPREPLY < <(compgen -W 'off low medium high' -- "$current")
                        ;;
                    controller-ringtone)
                        mapfile -t COMPREPLY < <(compgen -W 'tone-1 tone-2 tone-3 tone-4 tone-5 tone-6 tone-7 tone-8 tone-9 tone-10 custom random off' -- "$current")
                        ;;
                    boom-arm-action)
                        mapfile -t COMPREPLY < <(compgen -W 'disabled mute end-call full-mute' -- "$current")
                        ;;
                    boom-arm-guidance)
                        mapfile -t COMPREPLY < <(compgen -W 'sound-effects voice-prompts off' -- "$current")
                        ;;
                    audio-protection)
                        mapfile -t COMPREPLY < <(compgen -W 'basic-peakstop level-1 level-2 level-3 level-4 g616' -- "$current")
                        ;;
                    equalizer-60hz|equalizer-250hz|equalizer-1khz|equalizer-4khz|equalizer-7.6khz)
                        _jabridge_equalizer_completion "$current"
                        ;;
                    noise-cycle)
                        mapfile -t COMPREPLY < <(compgen -W 'off,hearthrough off,anc hearthrough,anc off,hearthrough,anc' -- "$current")
                        ;;
                    auto-sleep)
                        mapfile -t COMPREPLY < <(compgen -W 'never 15-min 30-min 1-hour 2-hours 4-hours 6-hours 8-hours' -- "$current")
                        ;;
                    mute-reminder)
                        mapfile -t COMPREPLY < <(compgen -W 'off 10-seconds 20-seconds 30-seconds 40-seconds 50-seconds 60-seconds' -- "$current")
                        ;;
                    sound-mode)
                        mapfile -t COMPREPLY < <(compgen -W 'normal bass treble' -- "$current")
                        ;;
                    headset-name|device-name|controller-name|bluetooth-name|speed-dial|speed-dial-2)
                        COMPREPLY=()
                        ;;
                    call-button|mute-button|three-dot-button|four-dot-button)
                        mapfile -t COMPREPLY < <(compgen -W 'none call-handling mute speed-dial busylight push-to-talk headset-busylight microsoft-teams music cortana' -- "$current")
                        ;;
                    *)
                        mapfile -t COMPREPLY < <(compgen -W 'on off' -- "$current")
                        ;;
                esac
                return
            fi
            ;;
        setup)
            mapfile -t COMPREPLY < <(compgen -W '--force --help' -- "$current")
            ;;
        service)
            if (( COMP_CWORD == 2 )); then
                mapfile -t COMPREPLY < <(compgen -W 'start status stop restart --help' -- "$current")
            fi
            ;;
        settings)
            if [[ "${COMP_WORDS[2]}" == "set" && $COMP_CWORD -eq 3 && "$current" == c* ]]; then
                mapfile -t COMPREPLY < <(compgen -W 'camera.runtime-zoom-mode camera.zoom-mode-in-config-mode camera.field-of-view-in-config-mode camera.power-frequency-in-config-mode camera.background-effects camera.hdr-enabled camera.camera-video-flicker camera.camera-transition-style controller.controller-name controller.controller-ringtone controller.controller-ringer-volume controller.smart-ringer controller.call-button controller.mute-button controller.three-dot-button controller.four-dot-button controller.speed-dial controller.speed-dial-2' -- "$current")
                return
            fi
            if (( COMP_CWORD == 2 )); then
                mapfile -t COMPREPLY < <(compgen -W 'list set --help' -- "$current")
                return
            fi
            if [[ "${COMP_WORDS[2]}" == "set" && $COMP_CWORD -eq 3 ]]; then
                mapfile -t COMPREPLY < <(compgen -W 'dongle.auto-pairing dongle.prioritize-computer-audio dongle.dedicated-call dongle.bluetooth-radio dongle.softphone-integration dongle.preferred-connection-mode dongle.computer-audio dongle.wireless-range dongle.headset-ringer headset.noise-control headset.noise-cycle headset.hearthrough-level headset.answer-on-undock headset.wind-noise-reduction headset.spatial-call-audio headset.spatial-media-audio headset.sidetone headset.in-call-busylight headset.on-head-detection headset.music-mode headset.auto-answer-on-head headset.auto-pause-music headset.reverse-stereo headset.smart-ringer headset.boom-arm-answer headset.auto-reject-call headset.button-sounds headset.firmware-upgrade-lock headset.prioritize-computer-audio headset.headset-ringer headset.headset-name headset.device-name headset.controller-name headset.bluetooth-name headset.speed-dial headset.speed-dial-2 headset.softphone-integration headset.intellitone-level headset.sidetone-level headset.voice-prompts headset.controller-ringer-volume headset.controller-ringtone headset.boom-arm-action headset.boom-arm-guidance headset.audio-protection headset.auto-sleep headset.power-saving headset.equalizer-60hz headset.equalizer-250hz headset.equalizer-1khz headset.equalizer-4khz headset.equalizer-7.6khz headset.mute-reminder headset.sound-mode headset.call-button headset.mute-button headset.three-dot-button headset.four-dot-button' -- "$current")
                mapfile -t -O "${#COMPREPLY[@]}" COMPREPLY < <(compgen -W 'controller.controller-name controller.controller-ringtone controller.controller-ringer-volume controller.smart-ringer controller.call-button controller.mute-button controller.three-dot-button controller.four-dot-button controller.speed-dial controller.speed-dial-2' -- "$current")
                mapfile -t -O "${#COMPREPLY[@]}" COMPREPLY < <(compgen -W 'camera.runtime-zoom-mode camera.zoom-mode-in-config-mode camera.field-of-view-in-config-mode camera.power-frequency-in-config-mode camera.background-effects camera.hdr-enabled camera.camera-video-flicker camera.camera-transition-style' -- "$current")
                return
            fi
            if [[ "${COMP_WORDS[2]}" == "set" && $COMP_CWORD -eq 4 ]]; then
                local setting_selector="${COMP_WORDS[3]}"
                setting_selector="${setting_selector/#controller./headset.}"
                case "$setting_selector" in
                    camera.runtime-zoom-mode|camera.zoom-mode-in-config-mode)
                        mapfile -t COMPREPLY < <(compgen -W 'fullScreen intelligentZoom activeSpeaker dynamicComposition smartGallery multiStream' -- "$current")
                        ;;
                    camera.field-of-view-in-config-mode)
                        mapfile -t COMPREPLY < <(compgen -W '_45deg _60deg _75deg _90deg' -- "$current")
                        ;;
                    camera.power-frequency-in-config-mode)
                        mapfile -t COMPREPLY < <(compgen -W 'automatic _50Hz _60Hz' -- "$current")
                        ;;
                    camera.background-effects)
                        mapfile -t COMPREPLY < <(compgen -W 'off blur black gray green white' -- "$current")
                        ;;
                    camera.camera-video-flicker)
                        mapfile -t COMPREPLY < <(compgen -W 'auto 50Hz 60Hz' -- "$current")
                        ;;
                    camera.camera-transition-style)
                        mapfile -t COMPREPLY < <(compgen -W 'speakers smooth' -- "$current")
                        ;;
                    dongle.headset-ringer)
                        mapfile -t COMPREPLY < <(compgen -W 'off on' -- "$current")
                        ;;
                    dongle.wireless-range)
                        mapfile -t COMPREPLY < <(compgen -W 'normal low very-low' -- "$current")
                        ;;
                    dongle.preferred-connection-mode)
                        mapfile -t COMPREPLY < <(compgen -W 'wideband-mono super-wideband-mono super-wideband-stereo' -- "$current")
                        ;;
                    dongle.computer-audio)
                        mapfile -t COMPREPLY < <(compgen -W 'disabled enabled' -- "$current")
                        ;;
                    headset.intellitone-level)
                        mapfile -t COMPREPLY < <(compgen -W '79-db 82-db 85-db 88-db 91-db' -- "$current")
                        ;;
                    headset.sidetone-level)
                        mapfile -t COMPREPLY < <(compgen -W '-9-db -6-db -3-db 0-db 3-db 6-db' -- "$current")
                        ;;
                    headset.noise-control)
                        mapfile -t COMPREPLY < <(compgen -W 'off hearthrough anc' -- "$current")
                        ;;
                    headset.hearthrough-level)
                        mapfile -t COMPREPLY < <(compgen -W 'level-1 level-2 level-3' -- "$current")
                        ;;
                    headset.voice-prompts)
                        mapfile -t COMPREPLY < <(compgen -W 'tones voice on off' -- "$current")
                        ;;
                    headset.controller-ringer-volume)
                        mapfile -t COMPREPLY < <(compgen -W 'off low medium high' -- "$current")
                        ;;
                    headset.controller-ringtone)
                        mapfile -t COMPREPLY < <(compgen -W 'tone-1 tone-2 tone-3 tone-4 tone-5 tone-6 tone-7 tone-8 tone-9 tone-10 custom random off' -- "$current")
                        ;;
                    headset.boom-arm-action)
                        mapfile -t COMPREPLY < <(compgen -W 'disabled mute end-call full-mute' -- "$current")
                        ;;
                    headset.boom-arm-guidance)
                        mapfile -t COMPREPLY < <(compgen -W 'sound-effects voice-prompts off' -- "$current")
                        ;;
                    headset.audio-protection)
                        mapfile -t COMPREPLY < <(compgen -W 'basic-peakstop level-1 level-2 level-3 level-4 g616' -- "$current")
                        ;;
                    headset.equalizer-60hz|headset.equalizer-250hz|headset.equalizer-1khz|headset.equalizer-4khz|headset.equalizer-7.6khz)
                        _jabridge_equalizer_completion "$current"
                        ;;
                    headset.noise-cycle)
                        mapfile -t COMPREPLY < <(compgen -W 'off,hearthrough off,anc hearthrough,anc off,hearthrough,anc' -- "$current")
                        ;;
                    headset.auto-sleep)
                        mapfile -t COMPREPLY < <(compgen -W 'never 15-min 30-min 1-hour 2-hours 4-hours 6-hours 8-hours' -- "$current")
                        ;;
                    headset.mute-reminder)
                        mapfile -t COMPREPLY < <(compgen -W 'off 10-seconds 20-seconds 30-seconds 40-seconds 50-seconds 60-seconds' -- "$current")
                        ;;
                    headset.sound-mode)
                        mapfile -t COMPREPLY < <(compgen -W 'normal bass treble' -- "$current")
                        ;;
                    headset.headset-name|headset.device-name|headset.controller-name|headset.bluetooth-name|headset.speed-dial|headset.speed-dial-2)
                        COMPREPLY=()
                        ;;
                    headset.call-button|headset.mute-button|headset.three-dot-button|headset.four-dot-button)
                        mapfile -t COMPREPLY < <(compgen -W 'none call-handling mute speed-dial busylight push-to-talk headset-busylight microsoft-teams music cortana' -- "$current")
                        ;;
                    *)
                        mapfile -t COMPREPLY < <(compgen -W 'on off' -- "$current")
                        ;;
                esac
                return
            fi
            ;;
        sound|audio)
            if (( COMP_CWORD == 2 )); then
                mapfile -t COMPREPLY < <(compgen -W 'status output input volume mute mic microphone music calls recover --help' -- "$current")
                return
            fi
            if [[ "${COMP_WORDS[2]}" == "mute" && $COMP_CWORD -eq 3 ]]; then
                mapfile -t COMPREPLY < <(compgen -W 'on off toggle' -- "$current")
                return
            fi
            if [[ ("${COMP_WORDS[2]}" == "mic" || "${COMP_WORDS[2]}" == "microphone") && $COMP_CWORD -eq 3 ]]; then
                mapfile -t COMPREPLY < <(compgen -W 'volume mute status' -- "$current")
                return
            fi
            if [[ ("${COMP_WORDS[2]}" == "mic" || "${COMP_WORDS[2]}" == "microphone") && "${COMP_WORDS[3]}" == "mute" && $COMP_CWORD -eq 4 ]]; then
                mapfile -t COMPREPLY < <(compgen -W 'on off toggle' -- "$current")
                return
            fi
            ;;
        use)
            if (( COMP_CWORD == 2 )); then
                mapfile -t COMPREPLY < <(compgen -W 'usb dongle --help' -- "$current")
            fi
            ;;
        firmware|fw)
            if (( COMP_CWORD == 2 )); then
                mapfile -t COMPREPLY < <(compgen -W 'status check download verify install detect manifest languages version --help' -- "$current")
                return
            fi
            case "${COMP_WORDS[2]}" in
                download)
                    if [[ "${COMP_WORDS[COMP_CWORD-1]}" == "--out" ]]; then
                        mapfile -t COMPREPLY < <(compgen -d -- "$current")
                    else
                        mapfile -t COMPREPLY < <(compgen -W '--pid --version --out --help' -- "$current")
                    fi
                    ;;
                verify|manifest)
                    mapfile -t COMPREPLY < <(compgen -W '--help' -- "$current"; compgen -f -- "$current")
                    ;;
                detect|languages)
                    mapfile -t COMPREPLY < <(compgen -f -- "$current")
                    ;;
                install)
                    if [[ "${COMP_WORDS[COMP_CWORD-1]}" == "--language" ]]; then
                        mapfile -t COMPREPLY < <(compgen -W 'English German French Japanese Korean Chinese' -- "$current")
                    else
                        mapfile -t COMPREPLY < <(compgen -W '--i-accept-risk --language --help' -- "$current"; compgen -f -- "$current")
                    fi
                    ;;
            esac
            ;;
    esac
}

complete -F _jabridge_completion jabridge ./jabridge
