# Laptop Unlock

Unlock and control a Windows laptop from your Android phone, and have your work open and waiting in the morning.
The phone and laptop talk directly to each other. No internet, account or cloud server is involved, unless you switch on the optional AI assistant.

**Status:** new. The lock-screen part has been tested in a simulator, not yet on a real Windows lock screen.
Your PIN and password keep working as before, so you always have another way in.

**Download:** [LaptopUnlock.exe](https://github.com/aibandhu15-collab/Index.html/raw/claude/sweet-clarke-9zsba8/download/LaptopUnlock.exe) for the laptop, [LaptopUnlock.apk](https://github.com/aibandhu15-collab/Index.html/raw/claude/sweet-clarke-9zsba8/download/LaptopUnlock.apk) for the phone.

## What it does

- **Fingerprint unlock.** Open the app beside the locked laptop and touch the sensor.
- **Face unlock** (optional, less secure, see below).
- **Routines.** At a set time, or after you sign in, open websites, programs and files. A sleeping laptop wakes for them.
  Your pages load *behind* the lock screen, so the laptop stays protected until you arrive and unlock it.
- **Remote control.** Lock, sleep, restart, shut down, open something, touchpad, keyboard, volume.
- **Voice.** Tap *Speak a command* and say, for example, "open file manager", "open Chrome and YouTube", "search for train times",
  "play old songs on YouTube", "open notepad and type hello", "close camera", "volume up", "take a screenshot", "lock laptop", "run morning routine".
  "Close" works like the X button: programs can still ask to save. For a website, it closes the tab that is showing.
  These quick commands are free and instant. Speech is recognised by the phone's own service (usually Google), which may need internet.

- **AI assistant** (optional, paid, needs internet). Say a whole task, such as "find trains from Pune to Delhi tomorrow and
  write them in Notepad". Claude looks at the screen and works the mouse and keyboard, while the phone shows each step,
  its questions, the rough cost and a Stop button.

## AI assistant

It is off until you switch it on: *Laptop Unlock > AI assistant* on the laptop, with an API key from platform.claude.com.

- **It sends pictures of the whole screen to Anthropic** while it works, which may keep them for 30 days. Close private things first.
- **You pay per task.** Set a monthly spending limit on platform.claude.com. A task stops by itself once its estimated cost
  passes $1, or after 20 minutes or 50 rounds.
- **It can make mistakes or be tricked by text on a page.** It is instructed to ask before it sends, buys, deletes or installs,
  and never to type passwords or use banking sites. Those are instructions, not guarantees, so watch it.
- Enforced by the program: no typing or clicking in command windows and registry tools, no Win+R, and administrator
  prompts stay out of reach.
- **Stop it** with *Stop* on the phone or Windows+L on the laptop. If the phone goes out of reach, the task carries on.
- The key is stored encrypted on the laptop, readable only by Windows itself and administrators.

## Set up

You need Windows 10 or 11 (64-bit, not an ARM laptop) and Android 8 or newer with a fingerprint registered.

1. **Know your Windows password.** Windows only lets a PIN be typed by hand, so the laptop needs the account *password*.
   With a Microsoft account, it is that account's password. Before you start, check that it works:
   lock the laptop, choose *Sign-in options*, and sign in with the password.
2. **Laptop:** run `LaptopUnlock.exe` and choose *Install and set up*. Windows warns that the publisher is unknown,
   because the program is not signed: *More info > Run anyway*.
3. **Phone:** open `LaptopUnlock.apk` and allow the installation.
4. Put both on the same Wi-Fi, **or** connect the laptop to the phone's hotspot (tick *Connect automatically*).
5. Scan the code the laptop shows. Press Windows+L and try it.

## A morning routine

Add a routine, for example 07:30 on weekdays, `chatgpt.com`. Then in the evening:

- Leave the laptop **asleep, not shut down**, and plugged in. No app can switch on a laptop that is fully off.
- Stay signed in (lock it, don't sign out). If nobody is signed in, the routine runs once you sign in.

Try it once with a time a few minutes ahead. Some laptops ignore wake timers; the routine then runs when you wake
the laptop yourself, if that is within 4 hours.

## How far does it reach?

As far as your Wi-Fi or hotspot does: typically a house, or 10 to 50 metres. Controlling a laptop in another town
without *any* internet is not possible with a normal laptop, as nothing connects the two. If both do have internet,
a private network app such as Tailscale can bridge the distance, but this firewall setup deliberately allows only the
local network, so that would need a change.

A sleeping laptop switches its Wi-Fi off, so the phone usually cannot reach it until it wakes.

## Security

- Unlocking the laptop and saving routines always need a fresh fingerprint or face check. For other controls the app asks once
  and then trusts you for 30 minutes, so do not hand your unlocked phone to others in that time.
- The laptop unlocks only after your phone's security chip signs a one-time request. The chip refuses to sign without
  your fingerprint. Copying the network traffic does not help an attacker.
- **Face unlock is weaker.** On most Android phones the chip does not accept a face, so the laptop has to trust the app's
  word, and some phones can be fooled by a photo. It is off unless you allow it while pairing.
- Your Windows password is stored encrypted on the laptop, readable only by Windows itself and administrators. It never
  goes to the phone. Someone who is already administrator on the laptop could extract it.
- **Lost phone?** On the laptop, open *Laptop Unlock > Remove a phone*.
- If Windows rejects the saved password once, it is deleted instead of retried, so your account does not get locked out.

## If something goes wrong

- *Laptop not found:* same Wi-Fi? Guest and office networks often block devices from seeing each other; use the hotspot.
- *You changed your Windows password:* Laptop Unlock > *Save my Windows password again*.
- *You added a fingerprint to the phone:* pair again. This is on purpose.
- *Trouble at the lock screen:* use your PIN as usual. To remove everything, choose *Uninstall* in the menu. In Windows
  Safe Mode the plug-in is not loaded at all.
- The log is `C:\ProgramData\LaptopUnlock\service.log` (open it as administrator).

## For developers

`./build.sh` builds and tests both halves. `laptop/core` holds protocol, pairing and scheduling (any OS);
`laptop/*_windows.go` the service and installer; `laptop/credprovider` the lock-screen plug-in; `android` the app.
`laptop/cmd/devserver` is a pretend laptop for testing the app.

Windows tests: build `credprovider/harness.cpp` to `harness.exe`, then run `go test .` in `laptop` as a normal user.
