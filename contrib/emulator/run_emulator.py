#!/usr/bin/env python3
"""q2-audiobookshelf on the Q2 Emulator, headless, with the app autoloaded.

The emulator's own headless door (emulator/agent_door.py) starts no SD card and no Wi-Fi, and the
windowed GUI takes --sd-card but leaves Emulator Wi-Fi to a menu click. This wrapper sets both
before the firmware loads, so the boot looks like a Q2 whose card is in and whose Wi-Fi connects:
our q2app says wifi=1, so Q2 Pod's follower scans the card at link-up and starts the app by itself.

    sudo python3 contrib/emulator/run_emulator.py --emulator ../q2-emulation \
        --firmware /path/to/update.tar --sd /tmp/q2sd --internet

The agent door answers on http://127.0.0.1:<port>; its address and token are in <work>/agent.json
(GET /status, /screenshot, /log; POST /tap, /key, /wheel, /restart). Needs root, like the emulator:
chroot, mounts and binfmt_misc. Put the app on the card first:

    cp -r target/shanlingq2/.audiobookshelf <sd folder>/
"""
import argparse
import pathlib
import sys
import threading
import time


def main():
    ap = argparse.ArgumentParser(description=__doc__,
                                 formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument('--emulator', type=pathlib.Path, default='../q2-emulation',
                    help='the q2-emulation checkout (default: %(default)s)')
    ap.add_argument('--firmware', type=pathlib.Path, required=True,
                    help='an update.tar, or a stock ZIP holding one')
    ap.add_argument('--sd', type=pathlib.Path, required=True,
                    help='folder to mount as the SD card; put .audiobookshelf/ in it first')
    ap.add_argument('--work', type=pathlib.Path, default=pathlib.Path.home() / '.cache/q2emu')
    ap.add_argument('--port', type=int, default=0, help='agent door port; 0 (default) picks a free one')
    ap.add_argument('--no-internet', action='store_true',
                    help='boot without Emulator Wi-Fi (the app then starts only from its row)')
    a = ap.parse_args()
    if not a.sd.is_dir():
        sys.exit(f'run_emulator.py: {a.sd} is not a folder (copy .audiobookshelf/ into it first)')
    if not (a.sd / '.audiobookshelf').is_dir():
        print(f'run_emulator.py: note: {a.sd} holds no .audiobookshelf yet', file=sys.stderr)
    emu = a.emulator.resolve() / 'emulator'
    if not (emu / 'emulator_gui.py').is_file():
        sys.exit(f'run_emulator.py: no emulator found at {emu}')
    if hasattr(sys, 'set_int_max_str_digits'):  # their modules may parse big ints from logs
        sys.set_int_max_str_digits(0)

    sys.path.insert(0, str(emu))
    from agent_door import Door                                   # noqa: E402  (the emulator's own door)
    from emulator_gui import FirmwareRunner, internet_tool, player  # noqa: E402

    runner = FirmwareRunner(a.work)
    runner.sd_card = a.sd
    runner.internet = not a.no_internet and internet_tool()
    if a.no_internet or not internet_tool():
        print('run_emulator.py: booting without Emulator Wi-Fi'
              + ('' if a.no_internet else ' (no internet tool: slirp4netns?)'), file=sys.stderr)
    door = Door(runner, port=a.port, player=lambda screen: player(screen, 'Orange', backdrop=None))
    door.file.chmod(0o644)  # a root run writes it 0600; the driving user reads it back
    print(f'agent door open: http://127.0.0.1:{door.port}  (token in {door.file})', flush=True)
    runner.load(a.firmware)  # the load runs on its own thread; poll() reports its progress
    try:
        while True:
            runner.poll()
            time.sleep(0.5)
    except KeyboardInterrupt:
        pass
    finally:
        door.close()
        runner.close()


if __name__ == '__main__':
    main()
