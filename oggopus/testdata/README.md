# Test fixtures

Small Ogg Opus files written by libopus (through ffmpeg) from synthetic
speech. The speech is text-to-speech from ffmpeg's `flite` source, so no
person's voice or recording is in the repository. The fixtures are released
under CC0 1.0.

| File | Mix | libopus settings |
| --- | --- | --- |
| `silk.opus` | SILK 20 ms | `-application voip -b:a 12k` |
| `hybrid.opus` | hybrid 20 ms (what Telegram clients send) | `-application voip -b:a 32k` |
| `celt.opus` | CELT 20 ms | `-application lowdelay -b:a 32k` |
| `f60.opus` | SILK and hybrid, 60 ms frames | `-application voip -b:a 16k -frame_duration 60` |
| `f10.opus` | CELT 10 ms | `-application audio -b:a 64k -frame_duration 10` |
| `stereo.opus` | two channels | `-ac 2 -application audio -b:a 48k` |
| `mixed.opus` | switches between SILK and hybrid | `-application voip -b:a 24k` |

## Regenerating

Generated with ffmpeg 8.1.2 and libopus. `speech.wav` is 3 s of mono 48 kHz
speech; `mixed.wav` is that speech, 0.6 s of silence, the speech again, cut
to 5 s.

```sh
ffmpeg -f lavfi -i "flite=text='Hello, this is a short test of the voice note decoder. One two three four five six seven.':voice=slt" \
  -ar 48000 -ac 1 -t 3 speech.wav
enc() { name=$1; shift; ffmpeg -y -i speech.wav -map_metadata -1 -c:a libopus "$@" $name.opus; }
enc silk -application voip -b:a 12k
enc hybrid -application voip -b:a 32k
enc celt -application lowdelay -b:a 32k
enc f60 -application voip -b:a 16k -frame_duration 60
enc f10 -application audio -b:a 64k -frame_duration 10
ffmpeg -y -i speech.wav -map_metadata -1 -ac 2 -c:a libopus -application audio -b:a 48k stereo.opus
ffmpeg -y -i speech.wav -f lavfi -t 0.6 -i anullsrc=r=48000:cl=mono -i speech.wav \
  -filter_complex "[0][1][2]concat=n=3:v=0:a=1,atrim=0:5" -ar 48000 -ac 1 mixed.wav
ffmpeg -y -i mixed.wav -map_metadata -1 -c:a libopus -application voip -b:a 24k mixed.opus
```

The text-to-speech output may change between flite versions, so regenerated
files differ byte for byte; update the golden hashes in `decode_test.go`
when you regenerate.

## Golden hashes

`decode_test.go` compares the SHA-256 of the decoded 48 kHz mono s16le with
a golden value. For `silk`, `hybrid`, `f60` and `mixed` the golden value is
libopus's own output (`ffmpeg -c:a libopus -i x.opus -f s16le -ar 48000 -ac 1 -`;
note that ffmpeg's default native Opus decoder is not bit-exact with libopus).
For `celt` and `f10` the Go decoder differs from libopus by one least
significant bit in a few samples (float rounding), so their golden values are
the decoder's own output and change only with a deliberate dependency bump.
