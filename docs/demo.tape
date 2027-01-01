# VHS tape script to record a live fleet-operator terminal demo GIF.
# Prerequisites: Docker + kind cluster running, operator deployed, demo workloads applied.
# Usage: vhs docs/demo.tape

Output docs/demo.gif
Set Shell "bash"
Set FontSize 14
Set Width 1200
Set Height 680
Set Theme "Catppuccin Mocha"

Type "# 1. Verify fleet-operator controller and FleetUpgrade CRD"
Enter
Sleep 500ms
Type "kubectl get pods -n fleet-operator-system"
Enter
Sleep 2s

Type "# 2. Apply a healthy staged rollout (1.0.0 -> 1.1.0)"
Enter
Sleep 500ms
Type "kubectl apply -f config/samples/upgrades_v1alpha1_fleetupgrade.yaml"
Enter
Sleep 2s

Type "# 3. Watch waves progress and complete"
Enter
Sleep 500ms
Type "kubectl get fleetupgrades -w"
Enter
Sleep 6s
Ctrl+C
Sleep 500ms

Type "# 4. Inspect events (PrechecksPassed -> WaveApplied -> HealthGatePassed -> Succeeded)"
Enter
Sleep 500ms
Type "kubectl get events --sort-by=.lastTimestamp | tail -n 10"
Enter
Sleep 4s
