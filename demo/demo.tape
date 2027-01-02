# VHS tape for the karl README demo.
# Run from the repository root: task demo

Output "demo.gif"
Set Shell "bash"
Set FontSize 25
Set Width 1600
Set Height 1100
Set TypingSpeed 35ms
Set LetterSpacing 1

Hide
Type "source /usr/share/bash-completion/bash_completion"
Enter
Type "source <(karl completion bash)"
Enter
Sleep 1s
Show

Type "export KARL_CONFIG=config.yaml"
Enter
Sleep 1s
Type "cat config.yaml"
Enter
Sleep 3s

Type "karl"
Enter
Sleep 3s

Type "karl get-pet-by-id 99"
Enter
Sleep 3s
