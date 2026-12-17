# HFSync

Find AI models on Hugging Face, download the version that fits your computer, and keep a backup on another disk.

![Find Models in HFSync, with the versions of a model open on the right](docs/screenshot.png)

## What it does
- **Find models:** search Hugging Face and see what each model can do, such as read images or understand audio.
- **Pick a version:** see every version of a model with its size, and download only the one you want.
- **Back up:** copy models to an external disk, or download straight to it when your computer is short on space.
- **Free up space:** see what your models take up, and delete them from your computer, your backup or both.

## How to install
Download the file for your computer:

| Computer | Download |
|---|---|
| Mac with Apple silicon (M1 or newer) | **[HFSync-macos-arm64.zip](https://github.com/frifox/hfsync/releases/latest/download/HFSync-macos-arm64.zip)** |
| Mac with an Intel processor | **[HFSync-macos-amd64.zip](https://github.com/frifox/hfsync/releases/latest/download/HFSync-macos-amd64.zip)** |
| Linux, Intel or AMD processor | **[HFSync-linux-amd64.tar.gz](https://github.com/frifox/hfsync/releases/latest/download/HFSync-linux-amd64.tar.gz)** |
| Linux, ARM processor | **[HFSync-linux-arm64.tar.gz](https://github.com/frifox/hfsync/releases/latest/download/HFSync-linux-arm64.tar.gz)** |

- **On a Mac** (macOS 14 or later): unzip it and move **HFSync** to your Applications folder.
- **On Linux** (Ubuntu 22.04, Debian 12 or newer, or similar): unpack it and run **HFSync**. If it doesn't start, install WebKitGTK 4.1 first: `sudo apt install libwebkit2gtk-4.1-0`.

To keep backups, open **Settings** and choose a folder under **Backup**, such as your external disk.

If you put HFSync on an external disk and open it from there, it uses that disk for backups by itself.

## Using it

### Find and download a model
1. Open **Find Models** and search by name, or paste a link to a model.
2. Click a model to see its versions.
3. Click **Local** to download a version to your computer, or **Backup** to download it to your backup disk.

If a button is grayed out, that disk is full or not connected. If you already have the version in one place, HFSync copies it to the other instead of downloading it again.

The dot beside each model shows what you have:

| Dot | Meaning |
|---|---|
| Gray | Not downloaded |
| Amber | Downloading, or only partly downloaded |
| Green | Downloaded |
| Red | Paused or interrupted: click the model to resume or delete it |

### Back up and delete
**Library** lists the models you have, and how much space each takes on your computer (**Local Cache**) and in your **Backup**.

- **Back up:** point at a model's size under **Local Cache** and click **Copy to Backup**. To copy it back, do the same under **Backup**. Tick several models to copy them together.
- **Delete:** point at a model's size and click **Delete**.
- **See what isn't backed up yet:** at the top right, leave **Local** on and turn **Backup** off.

Point at a progress bar to pause or cancel a download. **Activity** lists all downloads and copies, where you can also resume them.

## Good to know
- **Works with your other apps:** HFSync uses the standard Hugging Face folder, so models you download appear in other apps that use it, and models those apps downloaded appear in HFSync. Apps that keep models in a folder of their own don't share them.
- **Use models straight from the backup disk:** **Settings → Backup** has a line to copy for starting other apps with the backup as their model folder.
- **Deleting is safe for your other models:** some models share files. HFSync keeps any file another model still needs.
- **Backups are checked:** each copy is read back from the disk to make sure it isn't damaged.
- **Light or dark:** HFSync follows your system. To pick one yourself, use the switch at the top right of **Settings**.
- **Keep some internet for others:** set a **Maximum download speed** in **Settings**.
- **Unreliable internet:** **Settings** can have failed downloads retried by themselves, a number of times or until they work.
- **Backup disks on Linux:** exFAT and FAT disks don't work there, as they can't hold the links Hugging Face uses between files. Use a disk formatted as ext4, Btrfs or NTFS.
- **Private models, and models that need approval:** add your Hugging Face token in **Settings**. If a model has a lock, ask for access on its Hugging Face page first.

## Building from source
See [docs/development.md](docs/development.md).

## License

HFSync is free and open source under the [GNU AGPLv3.0](LICENSE), without any warranty.
